package history

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	termaproject "github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type RouteTarget struct {
	recovered bool
	Project   routing.Project
	Location  routing.Location
	Checkout  relay.CheckoutInfo
}

type cachedCwd struct {
	target     RouteTarget
	ok         bool
	skipReason string
}

type cwdResolver struct {
	state            routing.State
	router           *routing.Router
	authURL          string
	serverKey        bool
	serverKeyProject string
	serverKeyAuthURL string
	now              time.Time
	mu               sync.Mutex
	cache            map[string]cachedCwd
	worktrees        map[string]worktreeOrigin
}

func newCwdResolver(st routing.State, authURL string, serverKey bool, serverKeyProject, serverKeyAuthURL string, now time.Time) *cwdResolver {
	return &cwdResolver{
		state:            st,
		router:           routing.NewRouter(st),
		authURL:          authURL,
		serverKey:        serverKey,
		serverKeyProject: serverKeyProject,
		serverKeyAuthURL: serverKeyAuthURL,
		now:              now,
		cache:            map[string]cachedCwd{},
	}
}

func (r *cwdResolver) admitPath(enrollment string) func(cwd, target string, isDir bool) bool {
	return func(cwd, target string, isDir bool) bool {
		return hookrun.AdmitExistingTarget(cwd, target, isDir, func(gitDir, origin string) bool {
			loc := routing.Location{Kind: routing.OutsideGit}
			if gitDir != "" && routing.Owner(origin) != "" {
				loc = routing.Location{Kind: routing.Repository, Repository: origin}
			}
			d := r.router.Route(loc, r.now)
			return (d.Outcome == routing.Send || d.Outcome == routing.Hold) && d.EnrollmentID == enrollment
		})
	}
}

func (r *cwdResolver) resolvePlanned(ctx context.Context, seg agents.HistorySegment, unknownCwds map[string]bool) (RouteTarget, bool) {
	target, ok, _ := r.resolve(ctx, seg)
	return target, ok && (target.Location.Kind != routing.Unknown || unknownCwds[seg.Cwd])
}

func (r *cwdResolver) resolve(ctx context.Context, seg agents.HistorySegment) (RouteTarget, bool, string) {
	target, ok, reason := r.resolveCached(ctx, seg)
	if reason != SkipMissingCwd || seg.FallbackRepoURL != "" || seg.UnverifiedRepo || seg.RequiresCheckout || seg.ExpectedOutsideGit {
		return target, ok, reason
	}
	if origin, known := r.worktrees[worktreeKey(seg.Cwd)]; known {
		if origin.verified(ctx, seg) {
			seg.FallbackRepoURL = origin.remote
			target, ok, reason := r.resolveUncached(ctx, seg)
			target.recovered = true
			return target, ok, reason
		}
		return target, ok, reason
	}
	if r.serverKey || !routing.ValidAccount(r.state.Account) || r.state.Account == sendas.NoPersonLane ||
		!routing.UnknownToPersonal(r.state, r.now) || !missingUnclaimed(ctx, seg, r.worktrees) {
		return target, ok, reason
	}
	return r.routeCheckout(routing.Location{Kind: routing.Unknown}, relay.CheckoutInfo{Cwd: seg.Cwd})
}

func (sp *routeSessionPlan) hasRouteEvidence() bool {
	return sp.parentRoute != nil || len(sp.unknownCwds)+len(sp.recoveredCwds)+len(sp.requiredCheckouts) > 0
}

func (sp *routeSessionPlan) routeEvidenceValid(ctx context.Context, worktrees map[string]worktreeOrigin) bool {
	for cwd, expected := range sp.requiredCheckouts {
		loc, _, reason := locateSegmentCheckout(ctx, agents.HistorySegment{Cwd: cwd, RequiresCheckout: true})
		if reason != "" || loc.Kind != expected.Kind || !strings.EqualFold(loc.Repository, expected.Repository) {
			return false
		}
	}
	for cwd := range sp.recoveredCwds {
		seg := agents.HistorySegment{SourceSystem: sp.file.SourceSystem, SessionID: sp.file.SessionID, Cwd: cwd}
		if !worktrees[worktreeKey(cwd)].verified(ctx, seg) {
			return false
		}
	}
	for cwd := range sp.unknownCwds {
		seg := agents.HistorySegment{SourceSystem: sp.file.SourceSystem, SessionID: sp.file.SessionID, Cwd: cwd}
		if !missingUnclaimed(ctx, seg, worktrees) {
			return false
		}
	}
	return sp.parentsValid(ctx, worktrees)
}

func missingUnclaimed(ctx context.Context, seg agents.HistorySegment, worktrees map[string]worktreeOrigin) bool {
	cwd := seg.Cwd
	if ctx.Err() != nil || !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd || strings.TrimSpace(cwd) != cwd {
		return false
	}
	if !missingDirectory(cwd) {
		return false
	}
	root, unclaimed := seg.CheckWorktreePath(ctx)
	if root == "" {
		return unclaimed
	}
	if worktrees == nil {
		return false
	}
	origin, known := worktrees[worktreeKey(root)]
	if !known {
		return unclaimed
	}
	seg.Cwd = root
	return root != cwd && origin.verified(ctx, seg)
}

func missingDirectory(cwd string) bool {
	for dir := cwd; ; dir = filepath.Dir(dir) {
		fi, err := os.Lstat(dir)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(dir)
			return dir != cwd && fi.IsDir() && err == nil && resolved == dir
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir {
			return false
		}
	}
}

func (r *cwdResolver) resolveCached(ctx context.Context, seg agents.HistorySegment) (RouteTarget, bool, string) {
	cwd := strings.TrimSpace(seg.Cwd)
	if cwd == "" {
		return RouteTarget{}, false, SkipNoCwd
	}
	if seg.RequiresCheckout {
		seg.Cwd = cwd
		return r.resolveUncached(ctx, seg)
	}
	cacheKey := strings.Join([]string{cwd, seg.FallbackRepoURL, seg.FallbackBranch, strconv.FormatBool(seg.UnverifiedRepo), strconv.FormatBool(seg.ExpectedOutsideGit)}, "\x00")
	r.mu.Lock()
	hit, cached := r.cache[cacheKey]
	r.mu.Unlock()
	if cached {
		return hit.target, hit.ok, hit.skipReason
	}
	seg.Cwd = cwd
	target, ok, reason := r.resolveUncached(ctx, seg)
	r.mu.Lock()
	r.cache[cacheKey] = cachedCwd{target: target, ok: ok, skipReason: reason}
	r.mu.Unlock()
	return target, ok, reason
}

func (r *cwdResolver) resolveUncached(ctx context.Context, seg agents.HistorySegment) (RouteTarget, bool, string) {
	loc, checkout, skipReason := locateSegmentCheckout(ctx, seg)
	if skipReason != "" {
		return RouteTarget{}, false, skipReason
	}
	return r.routeCheckout(loc, checkout)
}

func (r *cwdResolver) routeCheckout(loc routing.Location, checkout relay.CheckoutInfo) (RouteTarget, bool, string) {
	baseTarget := RouteTarget{Location: loc, Checkout: checkout}
	d := r.router.Route(loc, r.now)
	if loc.Kind == routing.Unknown && (d.Outcome != routing.Send || d.Reason != routing.ReasonUnknownToPersonal) {
		return RouteTarget{}, false, SkipMissingCwd
	}
	switch d.Outcome {
	case routing.Send:
		project, ok := r.state.Project(d.EnrollmentID)
		if !ok {
			return baseTarget, false, SkipNotCollected
		}
		if project.Policy.CollectsNothing || project.Policy.Unset {
			return baseTarget, false, SkipNotCollected
		}
		if r.authURL != "" && project.AuthURL != "" && !sameHost(project.AuthURL, r.authURL) {
			return baseTarget, false, SkipWrongEnvironment
		}
		if r.serverKey {
			if r.authURL != "" && !sameHost(r.serverKeyAuthURL, r.authURL) {
				return baseTarget, false, SkipWrongEnvironment
			}
			if r.serverKeyProject == "" || project.ProjectID != r.serverKeyProject {
				return baseTarget, false, SkipNotCollected
			}
		}
		return RouteTarget{Project: project, Location: loc, Checkout: checkout}, true, ""
	case routing.Hold:
		if project, ok := r.state.Project(d.EnrollmentID); ok {
			baseTarget.Project = project
		}
		if d.Blocked != "" {
			return baseTarget, false, SkipProjectBlockedPrefix + string(d.Blocked)
		}
		return baseTarget, false, SkipProjectBlockedPrefix + string(d.Reason)
	default:
		return baseTarget, false, SkipNotCollected
	}
}

func locateSegmentCheckout(ctx context.Context, seg agents.HistorySegment) (routing.Location, relay.CheckoutInfo, string) {
	fallbackRepoURL, fallbackBranch := seg.FallbackRepoURL, seg.FallbackBranch
	abs := filepath.Clean(seg.Cwd)
	if !filepath.IsAbs(abs) {
		return routing.Location{}, relay.CheckoutInfo{}, SkipMissingCwd
	}
	if seg.UnverifiedRepo {
		return routing.Location{}, relay.CheckoutInfo{}, SkipOriginMismatch
	}
	recordedOrigin := ""
	if fallbackRepoURL != "" {
		if id := gitx.RepositoryID(fallbackRepoURL); routing.Owner(id) != "" {
			recordedOrigin = id
		}
	}
	info, statErr := os.Stat(abs)
	if statErr != nil || !info.IsDir() {
		if seg.RequiresCheckout {
			return routing.Location{}, relay.CheckoutInfo{}, SkipOriginMismatch
		}
		if recordedOrigin != "" {
			return routing.Location{Kind: routing.Repository, Repository: recordedOrigin}, relay.CheckoutInfo{
				Remote: gitx.NormalizeRemote(fallbackRepoURL),
				Origin: recordedOrigin,
				Branch: fallbackBranch,
				Cwd:    abs,
			}, ""
		}
		return routing.Location{}, relay.CheckoutInfo{}, SkipMissingCwd
	}

	root, gitDir, err := termaproject.Locate(ctx, abs)
	if err != nil {
		return routing.Location{}, relay.CheckoutInfo{}, SkipUnroutable
	}
	if seg.ExpectedOutsideGit && gitDir != "" {
		return routing.Location{}, relay.CheckoutInfo{}, SkipOriginMismatch
	}
	checkout := relay.CheckoutInfo{Cwd: abs}
	if gitDir != "" {
		checkout.Root = root
		origin, remoteURL := gitx.OriginFS(gitDir)
		checkout.Branch = cmp.Or(fallbackBranch, gitx.BranchFS(gitDir))
		if wtName, _, linked := gitx.LinkedWorktreeFS(gitDir); linked {
			checkout.Worktree = wtName
		}
		if routing.Owner(origin) != "" {
			if recordedOrigin != "" && !strings.EqualFold(origin, recordedOrigin) {
				return routing.Location{}, relay.CheckoutInfo{}, SkipOriginMismatch
			}
			checkout.Origin = origin
			checkout.Remote = remoteURL
			return routing.Location{Kind: routing.Repository, Repository: origin}, checkout, ""
		}
	}
	if recordedOrigin != "" {
		return routing.Location{}, relay.CheckoutInfo{}, SkipOriginMismatch
	}
	return routing.Location{Kind: routing.OutsideGit}, checkout, ""
}

func sameHost(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ua, ea := url.Parse(a)
	ub, eb := url.Parse(b)
	if ea != nil || eb != nil {
		return strings.EqualFold(strings.TrimRight(a, "/"), strings.TrimRight(b, "/"))
	}
	return strings.EqualFold(ua.Host, ub.Host)
}

func indexBySession(files []agents.HistoryFile) map[string]agents.HistoryFile {
	out := make(map[string]agents.HistoryFile, len(files))
	for _, f := range files {
		out[f.SessionID] = f
	}
	return out
}

func buildChildrenMap(files []agents.HistoryFile) map[string][]agents.HistoryFile {
	out := map[string][]agents.HistoryFile{}
	for _, f := range files {
		if f.ParentSessionID != "" && f.ParentSessionID != f.SessionID && !f.OneWayParent {
			out[f.ParentSessionID] = append(out[f.ParentSessionID], f)
		}
	}
	return out
}

func collectFamily(
	f agents.HistoryFile,
	bySession map[string]agents.HistoryFile,
	childrenByParent map[string][]agents.HistoryFile,
) (companions []agents.HistoryFile) {
	queue := []agents.HistoryFile{f}
	seenUp := map[string]bool{f.SessionID: true}
	for cur := f; cur.ParentSessionID != "" && !cur.OneWayParent; {
		pid := cur.ParentSessionID
		if seenUp[pid] {
			break
		}
		seenUp[pid] = true
		parent, ok := bySession[pid]
		if !ok {
			break
		}
		queue = append(queue, parent)
		cur = parent
	}
	visited := map[string]bool{}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur.SessionID] {
			continue
		}
		visited[cur.SessionID] = true
		if cur.SessionID != f.SessionID {
			companions = append(companions, cur)
		}
		queue = append(queue, childrenByParent[cur.SessionID]...)
	}
	return companions
}

func familyReadError(f agents.HistoryFile, companions []agents.HistoryFile) string {
	if f.CompanionReadError != "" {
		return f.CompanionReadError
	}
	for _, c := range companions {
		if c.CompanionReadError != "" {
			return c.CompanionReadError
		}
	}
	return ""
}

package history

import (
	"cmp"
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	termaproject "github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type RouteTarget struct {
	Team     routing.Team
	Location routing.Location
	Checkout relay.CheckoutInfo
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
	serverKeyTeam    string
	serverKeyAuthURL string
	now              time.Time
	cache            map[string]cachedCwd
}

func newCwdResolver(st routing.State, authURL string, serverKey bool, serverKeyTeam, serverKeyAuthURL string, now time.Time) *cwdResolver {
	return &cwdResolver{
		state:            st,
		router:           routing.NewRouter(st),
		authURL:          authURL,
		serverKey:        serverKey,
		serverKeyTeam:    serverKeyTeam,
		serverKeyAuthURL: serverKeyAuthURL,
		now:              now,
		cache:            map[string]cachedCwd{},
	}
}

func (r *cwdResolver) resolve(ctx context.Context, cwd, fallbackRepoURL, fallbackBranch string) (RouteTarget, bool, string) {
	cwd = strings.TrimSpace(cwd)
	cacheKey := cwd + "\x00" + fallbackRepoURL + "\x00" + fallbackBranch
	if hit, ok := r.cache[cacheKey]; ok {
		return hit.target, hit.ok, hit.skipReason
	}
	target, ok, reason := r.resolveUncached(ctx, cwd, fallbackRepoURL, fallbackBranch)
	r.cache[cacheKey] = cachedCwd{target: target, ok: ok, skipReason: reason}
	return target, ok, reason
}

func (r *cwdResolver) resolveUncached(ctx context.Context, cwd, fallbackRepoURL, fallbackBranch string) (RouteTarget, bool, string) {
	loc, checkout, skipReason := locateSegmentCheckout(ctx, cwd, fallbackRepoURL, fallbackBranch)
	if skipReason != "" {
		return RouteTarget{}, false, skipReason
	}
	baseTarget := RouteTarget{Location: loc, Checkout: checkout}
	d := r.router.Route(loc, r.now)
	switch d.Outcome {
	case routing.Send:
		team, ok := r.state.Team(d.EnrollmentID)
		if !ok {
			return baseTarget, false, SkipNotCollected
		}
		if team.Policy.CollectsNothing || team.Policy.Unset {
			return baseTarget, false, SkipNotCollected
		}
		if r.authURL != "" && team.AuthURL != "" && !sameHost(team.AuthURL, r.authURL) {
			return baseTarget, false, SkipWrongEnvironment
		}
		if r.serverKey {
			if r.authURL != "" && !sameHost(r.serverKeyAuthURL, r.authURL) {
				return baseTarget, false, SkipWrongEnvironment
			}
			if r.serverKeyTeam == "" || team.TeamID != r.serverKeyTeam {
				return baseTarget, false, SkipNotCollected
			}
		}
		return RouteTarget{Team: team, Location: loc, Checkout: checkout}, true, ""
	case routing.Hold:
		if team, ok := r.state.Team(d.EnrollmentID); ok {
			baseTarget.Team = team
		}
		if d.Blocked != "" {
			return baseTarget, false, SkipTeamBlockedPrefix + string(d.Blocked)
		}
		if d.EnrollmentID == "" && d.Reason == routing.ReasonUnknown {
			return baseTarget, false, SkipUnroutable
		}
		return baseTarget, false, SkipTeamBlockedPrefix + string(d.Reason)
	default:
		return baseTarget, false, SkipNotCollected
	}
}

func (r *cwdResolver) routesLocationTo(loc routing.Location, enrollmentID string) bool {
	if enrollmentID == "" {
		return false
	}
	d := r.router.Route(loc, r.now)
	return (d.Outcome == routing.Send || d.Outcome == routing.Hold) && d.EnrollmentID == enrollmentID
}

func (r *cwdResolver) routesWithFor(ctx context.Context, fixedEnrollmentID string) func(cwd, fallbackRepoURL, origin string, outsideGit bool) bool {
	return func(cwd, fallbackRepoURL, origin string, outsideGit bool) bool {
		enrollmentID := fixedEnrollmentID
		if enrollmentID == "" {
			target, ok, _ := r.resolve(ctx, cwd, fallbackRepoURL, "")
			if !ok {
				return false
			}
			enrollmentID = target.Team.EnrollmentID
		}
		if outsideGit {
			return r.routesLocationTo(routing.Location{Kind: routing.OutsideGit}, enrollmentID)
		}
		if routing.Owner(origin) == "" {
			return false
		}
		return r.routesLocationTo(routing.Location{Kind: routing.Repository, Repository: origin}, enrollmentID)
	}
}

func locateSegmentCheckout(ctx context.Context, cwd, fallbackRepoURL, fallbackBranch string) (routing.Location, relay.CheckoutInfo, string) {
	recordedOrigin := ""
	if fallbackRepoURL != "" {
		if id := gitx.RepositoryID(fallbackRepoURL); routing.Owner(id) != "" {
			recordedOrigin = id
		}
	}
	abs, present := "", false
	if cwd != "" && filepath.IsAbs(filepath.Clean(cwd)) {
		abs = filepath.Clean(cwd)
		info, statErr := os.Stat(abs)
		present = statErr == nil && info.IsDir()
	}
	if !present {
		if recordedOrigin != "" {
			return routing.Location{Kind: routing.Repository, Repository: recordedOrigin}, relay.CheckoutInfo{
				Remote: gitx.NormalizeRemote(fallbackRepoURL),
				Origin: recordedOrigin,
				Branch: fallbackBranch,
				Cwd:    abs,
			}, ""
		}
		return routing.Location{Kind: routing.Unknown}, relay.CheckoutInfo{Cwd: abs}, ""
	}

	root, gitDir, err := termaproject.Locate(ctx, abs)
	if err != nil {
		return routing.Location{}, relay.CheckoutInfo{}, SkipUnroutable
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

package history

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type fileSnapshot struct {
	modTime time.Time
	size    int64
	count   int
	token   string
	busy    bool
}

func snapshotActive(now time.Time, snap fileSnapshot, activeWindow time.Duration) bool {
	return changedWithin(now, snap.modTime, activeWindow) || (activeWindow > 0 && snap.busy)
}

func statSession(ctx context.Context, src agents.HistorySource, f agents.HistoryFile, companions []agents.HistoryFile) (fileSnapshot, string, error) {
	statter, ok := src.(agents.HistorySessionStatter)
	if !ok {
		snap, reason := statSessionFiles(f, companions)
		return snap, reason, nil
	}
	snap, err := statter.StatHistorySession(ctx, f, companions)
	switch {
	case err == nil:
		return fileSnapshot{modTime: snap.ModTime, size: snap.Size, token: snap.Token, busy: snap.Busy}, "", nil
	case errors.Is(err, context.Canceled):
		return fileSnapshot{}, "", err
	case ctx.Err() != nil:
		return fileSnapshot{}, "", ctx.Err()
	case errors.Is(err, fs.ErrNotExist):
		return fileSnapshot{}, SkipMissingFile, nil
	}
	return fileSnapshot{}, SkipUnreadable, nil
}

func statHistoryFile(f agents.HistoryFile) (fileSnapshot, string) {
	if f.Path == "" {
		return fileSnapshot{modTime: f.ModTime}, ""
	}
	var snap fileSnapshot
	known := map[string]bool{}
	add := func(path string) string {
		clean := filepath.Clean(path)
		if known[clean] {
			return ""
		}
		known[clean] = true
		fi, err := os.Lstat(clean)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return SkipUnreadable
		}
		if err != nil || !fi.Mode().IsRegular() {
			return SkipMissingFile
		}
		if fi.ModTime().After(snap.modTime) {
			snap.modTime = fi.ModTime()
		}
		snap.size += fi.Size()
		snap.count++
		return ""
	}
	for _, p := range append([]string{f.Path}, f.ExtraPaths...) {
		if reason := add(p); reason != "" {
			return fileSnapshot{}, reason
		}
	}
	for _, p := range f.SeenWatchFiles {
		known[filepath.Clean(p)] = true
	}
	for _, dir := range f.WatchDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fileSnapshot{}, SkipUnreadable
		}
		for _, ent := range entries {
			if ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(ent.Name(), ".jsonl") {
				continue
			}
			path := filepath.Join(dir, ent.Name())
			if known[path] {
				continue
			}
			fi, err := os.Lstat(path)
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				return fileSnapshot{}, SkipUnreadable
			case fi.Mode().IsRegular():
				return fileSnapshot{}, SkipActive
			}
		}
	}
	return snap, ""
}

func statSessionFiles(f agents.HistoryFile, descendants []agents.HistoryFile) (fileSnapshot, string) {
	snap, reason := statHistoryFile(f)
	if reason != "" {
		return fileSnapshot{}, reason
	}
	for _, d := range descendants {
		ds, reason := statHistoryFile(d)
		if reason != "" {
			return fileSnapshot{}, reason
		}
		if ds.modTime.After(snap.modTime) {
			snap.modTime = ds.modTime
		}
		snap.size += ds.size
		snap.count += ds.count
	}
	return snap, ""
}

func policyContentMatches(a, b config.Policy) bool {
	ap, at := a.Content()
	bp, bt := b.Content()
	return ap == bp && at == bt &&
		a.CollectsNothing == b.CollectsNothing &&
		a.Unset == b.Unset &&
		a.Mode == b.Mode &&
		a.Wildcards == b.Wildcards &&
		slices.Equal(a.Repositories, b.Repositories) &&
		a.UpdatedAt.Equal(b.UpdatedAt)
}

func routingPoliciesMatch(a, b routing.State, now time.Time) bool {
	if a.StateID != b.StateID || a.Account != b.Account || a.Profile != b.Profile || a.ConsentGeneration != b.ConsentGeneration {
		return false
	}
	if len(a.Projects) != len(b.Projects) {
		return false
	}
	for _, ta := range a.Projects {
		tb, ok := b.Project(ta.EnrollmentID)
		if !ok {
			return false
		}
		if ta.OrganizationID != tb.OrganizationID || ta.ProjectID != tb.ProjectID ||
			ta.Personal != tb.Personal || ta.AuthURL != tb.AuthURL ||
			ta.StateAt(now) != tb.StateAt(now) || !policyContentMatches(ta.Policy, tb.Policy) {
			return false
		}
	}
	return true
}

func recheckRouteProject(opts Options, enrollmentID string, now time.Time) (routing.State, routing.Project, string, string, bool, error) {
	st := opts.State
	if opts.ReloadState != nil {
		fresh, err := opts.ReloadState()
		if err != nil {
			if changed, ok := errors.AsType[*AccountChangedError](err); ok {
				return routing.State{}, routing.Project{}, "", "", false, changed
			}
			if errors.Is(err, ErrYielded) {
				return routing.State{}, routing.Project{}, "", "", false, err
			}
			if fatal := signInGoneError(err); opts.FailOnSignInLost && fatal != nil {
				return routing.State{}, routing.Project{}, "", "", false, fatal
			}
			return routing.State{}, routing.Project{}, SkipDeselected, err.Error(), false, nil
		}
		st = fresh
	}
	if st.Account != opts.Account {
		return routing.State{}, routing.Project{}, SkipDeselected, "active sign-in account changed during upload", false, nil
	}
	project, ok := st.Project(enrollmentID)
	if !ok {
		return routing.State{}, routing.Project{}, SkipDeselected, "project is no longer selected", false, nil
	}
	if state := project.StateAt(now); state != routing.Active {
		reason := string(state)
		return routing.State{}, routing.Project{}, SkipProjectBlockedPrefix + reason, "project is currently blocked (" + reason + ")", false, nil
	}
	if project.Policy.CollectsNothing || project.Policy.Unset {
		return routing.State{}, routing.Project{}, SkipNotCollected, "project policy no longer collects telemetry", false, nil
	}
	if opts.AuthURL != "" && project.AuthURL != "" && !sameHost(project.AuthURL, opts.AuthURL) {
		return routing.State{}, routing.Project{}, SkipWrongEnvironment, "project belongs to another environment", false, nil
	}
	if opts.ServerKey {
		if opts.AuthURL != "" && !sameHost(opts.ServerKeyAuthURL, opts.AuthURL) {
			return routing.State{}, routing.Project{}, SkipWrongEnvironment, "server key belongs to another environment", false, nil
		}
		if opts.ServerKeyProject == "" || project.ProjectID != opts.ServerKeyProject {
			return routing.State{}, routing.Project{}, SkipNotCollected, "project does not match configured server-key project", false, nil
		}
	}
	return st, project, "", "", true, nil
}

func orgEpochSnapshot(projects []routing.Project, orgID, authURL string) map[string]int64 {
	out := map[string]int64{}
	for _, t := range projects {
		if t.OrganizationID == orgID && t.AuthURL == authURL {
			out[t.EnrollmentID] = t.Epoch
		}
	}
	return out
}

func buildStampOptions(opts Options, target RouteTarget, userIDFor func(routing.Project, string) string) relay.StampOptions {
	endpoint := ""
	if opts.EndpointFor != nil {
		endpoint = opts.EndpointFor(target.Project.ProjectID)
	}
	userID := ""
	if userIDFor != nil {
		userID = userIDFor(target.Project, endpoint)
	}
	return relay.StampOptions{
		ProjectID: target.Project.ProjectID,
		Version:   opts.Version,
		UserID:    userID,
		Checkout:  target.Checkout,
	}
}

func sortedPlans(m map[string]*routeSessionPlan) []*routeSessionPlan {
	out := make([]*routeSessionPlan, 0, len(m))
	for _, sp := range m {
		out = append(out, sp)
	}
	root := map[string]string{}
	var find func(k string) string
	find = func(k string) string {
		r, ok := root[k]
		if !ok || r == k {
			return k
		}
		r = find(r)
		root[k] = r
		return r
	}
	for _, sp := range out {
		if pk := parentKey(sp); pk != "" && m[pk] != nil {
			a, b := find(sp.key), find(pk)
			if a != b {
				root[max(a, b)] = min(a, b)
			}
		}
	}
	newest := map[string]time.Time{}
	for _, sp := range out {
		r := find(sp.key)
		if sp.file.ModTime.After(newest[r]) {
			newest[r] = sp.file.ModTime
		}
	}
	slices.SortFunc(out, func(a, b *routeSessionPlan) int {
		ra, rb := find(a.key), find(b.key)
		return cmp.Or(newest[rb].Compare(newest[ra]), strings.Compare(ra, rb), b.file.ModTime.Compare(a.file.ModTime), strings.Compare(a.key, b.key))
	})
	return orderParentsFirst(out)
}

type dryRunRouteEst struct {
	project routing.Project
	records int
	bytes   int64
}

func measureDryRunSession(
	ctx context.Context,
	opts Options,
	src agents.HistorySource,
	f agents.HistoryFile,
	key string,
	resolver *cwdResolver,
	unknownCwds map[string]bool,
	existingStates map[string]RouteState,
	resumableByRoute map[string]map[string]bool,
	userIDFor func(routing.Project, string) string,
	sum *Summary,
) (map[string]dryRunRouteEst, error) {
	byRoute := map[string]dryRunRouteEst{}
	writers := map[string]*ChunkWriter{}
	tooLarge := map[string]bool{}
	writerFor := func(eid string) *ChunkWriter {
		if w := writers[eid]; w != nil {
			return w
		}
		w := NewChunkWriter(opts.MaxReqBytes, func(ch Chunk) error {
			cur := byRoute[eid]
			cur.bytes += int64(len(ch.Body))
			byRoute[eid] = cur
			return nil
		})
		writers[eid] = w
		return w
	}
	noteChunkErr := func(eid string, err error) error {
		if _, ok := errors.AsType[*PermanentError](err); ok {
			tooLarge[eid] = true
			return nil
		}
		return err
	}
	consented := sourceConsentMemo(src, opts)
	readOpts := agents.HistoryReadOptions{
		IncludeSupplemental: true,
		ParentPresent:       func(string) bool { return true },
	}
	err := src.ReadHistory(ctx, f, readOpts, func(seg agents.HistorySegment) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if seg.RecordCount == 0 {
			return nil
		}
		target, ok := resolver.resolvePlanned(ctx, seg, unknownCwds)
		if !ok || !consented(target.Project.Policy.Global()) {
			return nil
		}
		eid := target.Project.EnrollmentID
		if f.OutsideSince && !resumableByRoute[eid][key] {
			return nil
		}
		st, hasState := existingStates[eid]
		_, prevFailed := st.IsFailed(key)
		if hasState && (st.IsDone(key) || prevFailed && !opts.RetryFailed) {
			cur := byRoute[eid]
			cur.project = target.Project
			cur.records += seg.RecordCount
			byRoute[eid] = cur
			return nil
		}
		var resumeMax time.Time
		if prev := st.resumeModTime(key); !prev.IsZero() && f.ModTime.After(prev) {
			resumeMax = prev
		}
		prepared, n := prepareSegmentForUpload(seg, opts.Filter, target.Project.Policy, buildStampOptions(opts, target, userIDFor), resumeMax)
		if n == 0 || prepared.Empty() {
			sum.addSkippedSegment(SkipEmptyAfterFilter, 1)
			return nil
		}
		cur := byRoute[eid]
		cur.project = target.Project
		cur.records += n
		byRoute[eid] = cur
		if tooLarge[eid] {
			return nil
		}
		return noteChunkErr(eid, writerFor(eid).AddPrepared(prepared))
	})
	if err != nil {
		return byRoute, err
	}
	for eid, w := range writers {
		if tooLarge[eid] {
			continue
		}
		if err := noteChunkErr(eid, w.Flush()); err != nil {
			return byRoute, err
		}
	}
	for eid, w := range writers {
		if tooLarge[eid] || w.Dropped() == 0 {
			continue
		}
		cur := byRoute[eid]
		if cur.records -= w.Dropped(); cur.records <= 0 {
			tooLarge[eid] = true
			continue
		}
		byRoute[eid] = cur
	}
	for eid := range tooLarge {
		delete(byRoute, eid)
		sum.addSkippedSession(SkipRecordTooLarge, 1)
	}
	return byRoute, nil
}

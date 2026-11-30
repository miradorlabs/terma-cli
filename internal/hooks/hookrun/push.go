package hookrun

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

const PushesDir = "pushes-v2"

const (
	MaxPushCommits  = 500
	maxPushWalk     = 10000
	maxPushSessions = 100
	maxPushInput    = 4 << 20
	pushWait        = 10 * time.Minute
	pushPoll        = 250 * time.Millisecond
	pushRetention   = 24 * time.Hour
	pushAbandoned   = pushWait + 5*time.Minute
)

type PushRef struct {
	LocalRef       string `json:"local_ref"`
	LocalSHA       string `json:"local_sha"`
	RemoteRef      string `json:"remote_ref"`
	RemoteSHA      string `json:"remote_sha"`
	Tracking       string `json:"tracking,omitempty"`
	TrackingBefore string `json:"tracking_before,omitempty"`
	Reported       bool   `json:"reported,omitempty"`
}

func ParsePushInput(input string) []PushRef {
	var refs []PushRef
	for line := range strings.Lines(input) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), " ")
		if len(f) != 4 || !gitx.ValidOID(f[1]) || !gitx.ValidOID(f[3]) || gitx.ZeroOID(f[1]) {
			continue
		}
		if !strings.HasPrefix(f[2], "refs/heads/") {
			continue
		}
		refs = append(refs, PushRef{LocalRef: f[0], LocalSHA: f[1], RemoteRef: f[2], RemoteSHA: f[3]})
	}
	return refs
}

var gitPushPID = func() int {
	if pids := claimPIDs(); len(pids) > 1 {
		return pids[1]
	}
	return 0
}

type pushRecord struct {
	ID       string      `json:"id"`
	Time     time.Time   `json:"time"`
	GitPID   int         `json:"git_pid,omitempty"`
	Root     string      `json:"root"`
	GitDir   string      `json:"git_dir"`
	Remote   string      `json:"remote,omitempty"`
	Refs     []PushRef   `json:"refs"`
	Excluded []string    `json:"excluded,omitempty"`
	Event    spool.Event `json:"event"`
}

func PrePush(ctx context.Context, env Env) error {
	if len(env.Args) < 2 || env.AwaitPush == nil || env.Stdin == nil {
		return nil
	}
	r, err := env.Repo(ctx)
	if err != nil {
		r = env.sandboxedGitRepo(ctx)
	}
	if r == nil || r.GitDir == "" {
		return nil
	}
	input, err := io.ReadAll(io.LimitReader(env.Stdin, maxPushInput))
	if err != nil {
		return nil
	}
	refs := ParsePushInput(string(input))
	if len(refs) == 0 || env.lostOutside(r, len(refs)) {
		return nil
	}
	remote, url := env.Args[0], env.Args[1]
	if remote == url && !gitx.RemoteFS(r.GitDir, remote) {
		remote = ""
	}
	rec := pushRecord{ID: rand.Text(), Time: env.Time(), Root: r.Root, GitDir: r.GitDir, Remote: remote, Refs: refs}
	rec.GitPID = gitPushPID()
	tracked := "refs/remotes/"
	if remote != "" {
		tracked += remote + "/"
	}
	branches, _ := gitx.RefsFS(r.GitDir, tracked)
	rec.Excluded = slices.Compact(slices.Sorted(maps.Values(branches)))
	for i, ref := range rec.Refs {
		tracking, ok := gitx.TrackingRefFS(r.GitDir, remote, ref.RemoteRef)
		if !ok {
			continue
		}
		if before, readable := gitx.RefFS(r.GitDir, tracking); readable {
			rec.Refs[i].Tracking, rec.Refs[i].TrackingBefore = tracking, before
		}
	}
	attrs := map[string]any{}
	if remote != "" {
		attrs[semconv.TermaPushRemoteNameKey] = remote
	}
	if u := gitx.NormalizeRemote(url); u != "" {
		attrs[semconv.TermaPushRemoteURLKey] = u
	}
	if origin := r.Remote; origin != "" {
		attrs[semconv.VCSRepositoryURLFullKey] = origin
	}
	if root := r.workTree(); root != "" {
		attrs[semconv.TermaRepositoryRootKey] = root
	}
	vcsAttrs(attrs, r)
	rec.Event = env.stampFor(r, spool.Event{Name: semconv.TermaPushEvent, Time: rec.Time, Attrs: attrs})
	path := filepath.Join(env.StateDir, PushesDir, rec.ID+".json")
	if env.Routing != nil && r.dest == nil {
		env.park(r, parkedPushes, rec)
		return nil
	}
	if err := config.WriteJSON(path, rec, 0o600); err != nil {
		env.Logf("record push: %v", err)
		env.park(r, parkedPushes, rec)
		return nil
	}
	env.AwaitPush(path)
	return nil
}

func (e Env) unparkPushes(r *Repo) {
	if e.AwaitPush == nil {
		return
	}
	var recorded []string
	err := r.parking().Unpark(parkedPushes, func(lines []byte) error {
		var kept []pushRecord
		noDest := 0
		for line := range bytes.Lines(lines) {
			var rec pushRecord
			if json.Unmarshal(line, &rec) != nil || rec.ID == "" {
				continue
			}
			if e.Routing != nil && rec.Event.Enrollment == "" {
				noDest += max(len(rec.Refs), 1)
			} else {
				kept = append(kept, rec)
			}
		}
		for _, rec := range kept {
			path := filepath.Join(e.StateDir, PushesDir, rec.ID+".json")
			if err := config.WriteJSON(path, rec, 0o600); err != nil {
				return err
			}
			recorded = append(recorded, path)
		}
		return e.countUnparkNoDest(r, len(kept) > 0, noDest)
	})
	if err != nil {
		e.Logf("unpark pushes: %v", err)
		return
	}
	for _, path := range recorded {
		e.AwaitPush(path)
	}
}

func AwaitPush(ctx context.Context, env Env, path string) {
	rec, err := readPush(path)
	if err != nil {
		return
	}
	for rec.GitPID > 0 && procinfo.Alive(rec.GitPID) && time.Since(rec.Time) < pushWait {
		select {
		case <-ctx.Done():
			return
		case <-time.After(pushPoll):
		}
	}
	reportPush(ctx, env, path, rec)
}

func SweepPushes(ctx context.Context, env Env) {
	dir := filepath.Join(env.StateDir, PushesDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil || e.IsDir() || time.Since(info.ModTime()) < pushAbandoned {
			continue
		}
		switch {
		case strings.HasSuffix(path, takenSuffix):
			if err := config.Rename(path, strings.TrimSuffix(path, takenSuffix)); err != nil {
				continue
			}
			path = strings.TrimSuffix(path, takenSuffix)
		case !strings.HasSuffix(path, ".json"):
			continue
		}
		rec, err := readPush(path)
		if err != nil {
			_ = config.Remove(path)
			continue
		}
		reportPush(ctx, env, path, rec)
	}
}

const takenSuffix = ".taken"

func readPush(path string) (pushRecord, error) {
	var rec pushRecord
	data, err := os.ReadFile(path)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, err
	}
	if rec.ID == "" || rec.Root == "" || rec.GitDir == "" {
		return rec, errors.New("incomplete push record")
	}
	return rec, nil
}

func reportPush(ctx context.Context, env Env, path string, rec pushRecord) {
	taken := path + takenSuffix
	if err := config.Rename(path, taken); err != nil {
		return
	}
	now := time.Now()
	_ = os.Chtimes(taken, now, now)
	exited := rec.GitPID > 0 && !procinfo.Alive(rec.GitPID)
	emitted, failed := false, false
	for i, ref := range rec.Refs {
		if ref.Reported {
			continue
		}
		ev, sessions, walked, ok := pushEvent(ctx, env, rec, i, ref, exited)
		switch {
		case !ok:
			failed = true
		case !walked:
			env.CountLost(nil, sendas.LostAmbiguousPush, 1)
			rec.Refs[i].Reported = true
		default:
			if env.Routing != nil && ev.Enrollment == "" {
				env.CountLost(nil, LostNoDestination, 1)
				rec.Refs[i].Reported = true
				continue
			}
			lane, owned := pushLane(rec.lane(), pushStore(env, rec), sessions)
			if !owned {
				env.CountLost(nil, sendas.LostAmbiguousPush, 1)
				rec.Refs[i].Reported = true
				continue
			}
			ev.Account, ev.NoPerson = lane.Account, lane.NoPerson
			if env.emitAsCollected(ev) {
				emitted, rec.Refs[i].Reported = true, true
			} else {
				failed = true
			}
		}
	}
	if failed && time.Since(rec.Time) < pushRetention {
		if err := config.WriteJSON(path, rec, 0o600); err != nil {
			env.Logf("keep push record: %v", err)
		}
	}
	if err := config.Remove(taken); err != nil && !errors.Is(err, fs.ErrNotExist) {
		env.Logf("remove push record: %v", err)
	}
	if emitted && env.Flush != nil {
		env.Flush()
	}
}

func pushStore(env Env, rec pushRecord) *session.Store {
	dir, err := project.StoreDir(env.StateDir, rec.Root, rec.GitDir)
	if err != nil {
		return session.Open(filepath.Join(rec.GitDir, project.GitStoreDir))
	}
	return session.Open(dir)
}

func pushEvent(ctx context.Context, env Env, rec pushRecord, i int, ref PushRef, exited bool) (_ spool.Event, all []trailer.Trailer, walked, ok bool) {
	attrs := maps.Clone(rec.Event.Attrs)
	if attrs == nil {
		attrs = map[string]any{}
	}
	rng, exclude := semconv.TermaPushRangeNewBranch, rec.Excluded
	if rec.Remote == "" {
		rng = semconv.TermaPushRangeFallback
	}
	if !gitx.ZeroOID(ref.RemoteSHA) {
		attrs[semconv.TermaPushOldRevisionKey] = ref.RemoteSHA
		if gitx.HasCommit(ctx, rec.Root, ref.RemoteSHA) {
			rng, exclude = semconv.TermaPushRangeUpdate, []string{ref.RemoteSHA}
			if ancestor, ok := gitx.IsAncestor(ctx, rec.Root, ref.RemoteSHA, ref.LocalSHA); ok {
				attrs[semconv.TermaPushForcedKey] = !ancestor
			}
		} else {
			rng = semconv.TermaPushRangeFallback
		}
	}
	walk := cmp.Or(env.pushWalk, maxPushWalk)
	commits, err := gitx.Commits(ctx, rec.Root, ref.LocalSHA, exclude, walk+1)
	if err != nil {
		env.Logf("pushed commits: %v", err)
		return spool.Event{}, nil, false, false
	}
	walked = len(commits) <= walk
	commits = commits[:min(len(commits), walk)]
	shas, sessions, all := pushedLists(commits)
	ids := sessionIDs(sessions)
	status := semconv.TermaPushStatusUnknown
	if exited && ref.Tracking != "" && ref.TrackingBefore != ref.LocalSHA {
		if after, readable := gitx.RefFS(rec.GitDir, ref.Tracking); readable && after == ref.LocalSHA {
			status = semconv.TermaPushStatusTrackingRefUpdated
		}
	}
	attrs[semconv.TermaPushIDKey] = rec.ID + "-" + strconv.Itoa(i)
	attrs[semconv.TermaPushStatusKey] = status
	attrs[semconv.TermaPushLocalRefKey] = ref.LocalRef
	attrs[semconv.TermaPushRemoteRefKey] = ref.RemoteRef
	attrs[semconv.TermaPushNewRevisionKey] = ref.LocalSHA
	attrs[semconv.TermaPushRangeKey] = rng
	attrs[semconv.TermaPushCommitsKey] = shas
	attrs[semconv.TermaPushCommitCountKey] = len(commits)
	attrs[semconv.TermaPushCommitsTruncatedKey] = len(shas) < len(commits)
	attrs[semconv.TermaPushSessionIDsKey] = ids
	attrs[semconv.TermaPushSessionsKey] = sessionsAttr(sessions)
	ev := rec.Event
	ev.Attrs = attrs
	if len(ids) > 0 {
		ev.SessionID = ids[0]
	}
	return ev, all, walked, true
}

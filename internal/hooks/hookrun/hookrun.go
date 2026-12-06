package hookrun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const ManifestRetention = 14 * 24 * time.Hour

type Env struct {
	Now       time.Time
	Cwd       string
	Args      []string
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	ConfigDir string
	StateDir  string
	Spool     *spool.Spool
	Version   string
	Debug     bool
	OnClaim   func(root string)
	Flush     func()
	AwaitPush func(path string)
	Getenv    func(string) string
	Detach    func(dir string, args ...string)

	HistoryDone func(enrollment, source, sessionID string) (map[string]int64, bool)

	Policy    config.Policy
	Account   string
	ServerKey bool
	Project   string
	Agents    []string
	Routing   *Routing
	afterOwns func()
	pushWalk  int

	parent string
}

func (e Env) Time() time.Time {
	if e.Now.IsZero() {
		return time.Now()
	}
	return e.Now
}

func (e Env) Logf(format string, args ...any) {
	if e.Debug && e.Stderr != nil {
		fmt.Fprintf(e.Stderr, "terma hook: "+format+"\n", args...)
	}
}

func (e Env) emit(ev spool.Event) bool {
	return e.emitWith(ev, e.Spool.Append)
}

func (e Env) emitAsCollected(ev spool.Event) bool {
	return e.emitWith(ev, e.Spool.AppendAsCollected)
}

func (e Env) emitWith(ev spool.Event, appendEvents func(...spool.Event) error) bool {
	if e.Spool == nil {
		return false
	}
	if ev.Time.IsZero() {
		ev.Time = e.Time()
	}
	if err := appendEvents(ev); err != nil {
		e.Logf("spool append failed: %v", err)
		return false
	}
	return true
}

type Repo struct {
	Root       string
	GitDir     string
	Store      *session.Store
	ProjectID  string
	Name       string
	Worktree   string
	Repository config.Repository
	Remote     string
	dest       *dest
}

func (r *Repo) claim(tool string) claim.Claim {
	c := claim.Claim{ProjectID: r.ProjectID, Tool: tool, Repo: r.Name, Worktree: r.Worktree, Repository: r.Repository,
		Root: r.workTree(), Remote: r.Remote, Branch: gitx.BranchFS(r.GitDir)}
	if r.dest != nil {
		if r.dest.loc.Kind == routing.Repository {
			c.Kind = claim.KindRepository
		} else {
			c.Kind, c.Repository = claim.KindOutsideGit, config.Repository{}
		}
	}
	return c
}

func (r *Repo) workTree() string {
	if r == nil || r.GitDir == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(r.Root); err == nil {
		return resolved
	}
	return r.Root
}

var ErrNotAdmitted = errors.New("not among the project's repositories")

func (e *Env) Open(ctx context.Context, sessionID, cwd string) (*Repo, bool) {
	if !session.ValidID(sessionID) {
		e.Logf("ignoring unsafe session id")
		return nil, false
	}
	e.Cwd = cmp.Or(cwd, e.Cwd)
	r, err := e.Repo(ctx)
	if err != nil {
		e.Logf("no repository to record: %v", err)
		return nil, false
	}
	return r, true
}

func (e Env) Repo(ctx context.Context) (*Repo, error) {
	r, err := e.resolve(ctx)
	if err == nil {
		e.unpark(r)
	}
	return r, err
}

func (e Env) resolve(ctx context.Context) (*Repo, error) {
	if e.Routing != nil {
		return e.resolveRouted(ctx)
	}
	root, gitDir, id, remote, err := e.locate(ctx)
	if err != nil {
		return nil, err
	}
	if !e.Policy.Admits(id) {
		return nil, ErrNotAdmitted
	}
	storeDir, err := project.StoreDir(e.StateDir, root, gitDir)
	if err != nil {
		return nil, err
	}
	r := &Repo{Root: root, GitDir: gitDir, Store: e.store(storeDir), Repository: id, Remote: remote}
	r.Name, r.Worktree = CheckoutNames(root, gitDir)
	r.ProjectID = e.Project
	if e.Policy.Global() {
		r.ProjectID = e.Policy.DefaultProjectID
	}
	return r, nil
}

func (e Env) Admits(ctx context.Context, dir string) bool {
	e.Cwd = dir
	if e.Routing != nil {
		if !e.Routing.Usable() {
			return false
		}
		r, err := e.routeHere(ctx)
		return err == nil && r.dest.collected()
	}
	_, _, id, _, err := e.locate(ctx)
	return err == nil && e.Policy.Admits(id)
}

func (e Env) locate(ctx context.Context) (root, gitDir string, id config.Repository, remote string, err error) {
	root, gitDir, ok := gitx.LocateFS(e.Cwd)
	if !ok {
		if root, gitDir, err = project.Locate(ctx, e.Cwd); err != nil {
			return "", "", id, "", err
		}
	}
	id.Origin, remote = gitx.OriginFS(gitDir)
	return root, gitDir, id, remote, nil
}

func (e Env) EmitFor(r *Repo, ev spool.Event) bool { return e.emitFor(r, ev, true) }

func (e Env) EmitForSession(r *Repo, ev spool.Event) bool {
	return e.emitFor(r, ev, false)
}

func (e Env) emitFor(r *Repo, ev spool.Event, claimAgent bool) bool {
	if e.lost(r, 1) {
		return true
	}
	ev = e.stampFor(r, ev)
	e.claimForRelay(r, ev, claimAgent)
	return e.emitOrPark(r, ev)
}

func (e Env) EmitSpooled(r *Repo, ev spool.Event) bool {
	if e.lost(r, 1) {
		return true
	}
	ev = e.stampFor(r, ev)
	e.claimForRelay(r, ev, true)
	return e.emit(e.enqueued(ev))
}

func (e Env) AppendFor(r *Repo, ev spool.Event) error {
	if e.Spool == nil {
		return errors.New("no spool")
	}
	if e.Routing != nil && (r == nil || !r.dest.collected()) {
		return nil
	}
	return e.appendStamped(r, e.stampFor(r, ev))
}

func (e Env) appendStamped(r *Repo, ev spool.Event) error {
	if e.lost(r, 1) {
		return nil
	}
	ev = e.enqueued(ev)
	if ev.Time.IsZero() {
		ev.Time = e.Time()
	}
	return e.Spool.Append(ev)
}

func (e Env) enqueued(ev spool.Event) spool.Event {
	if ev.EnqueuedAt.IsZero() && !ev.Time.IsZero() {
		ev.EnqueuedAt = e.Time()
	}
	return ev
}

func (e Env) emitOrPark(r *Repo, ev spool.Event) bool {
	ev = e.enqueued(ev)
	if ev.Time.IsZero() {
		ev.Time = e.Time()
	}
	return e.emit(ev) || e.park(r, parkedEvents, ev)
}

func (e Env) stampFor(r *Repo, ev spool.Event) spool.Event {
	if e.Routing == nil || r == nil || r.dest == nil {
		return e.stamp(r, ev)
	}
	return e.destine(ev, r.dest)
}

func (e Env) stamp(r *Repo, ev spool.Event) spool.Event {
	ev.Global = e.Policy.Global()
	if ev.Account == "" && !ev.NoPerson {
		l := e.lane()
		ev.Account, ev.NoPerson = l.Account, l.NoPerson
	}
	if r != nil {
		ev.Repository = r.Repository
	}
	if r != nil && r.ProjectID != "" {
		if ev.Attrs == nil {
			ev.Attrs = map[string]any{}
		}
		ev.Attrs[AttrProjectID] = r.ProjectID
	}
	return ev
}

func (e Env) claimForRelay(r *Repo, ev spool.Event, claimAgent bool) {
	if e.Routing != nil {
		e.placeFor(r, ev, claimAgent)
		return
	}
	if r == nil || r.ProjectID == "" || ev.SessionID == "" || e.lane().Lost != "" {
		return
	}
	tool, _ := ev.Attrs[semconv.GenAIMainAgentNameKey].(string)
	c := r.claim(tool)
	c.Cwd, c.PIDs, c.Account = e.workingDir(), claimPIDs(), e.claimAccount()
	c.Parent = e.parent
	claim.Write(e.StateDir, ev.SessionID, c, e.Time())
	if agent, _ := ev.Attrs[semconv.TermaAgentIDKey].(string); claimAgent && agent != "" && agent != ev.SessionID {
		claim.Write(e.StateDir, agent, c, e.Time())
	}
	if e.OnClaim != nil {
		e.OnClaim(r.Root)
	}
}

func CheckoutNames(root, gitDir string) (name, worktree string) {
	name = filepath.Base(root)
	if wt, main, ok := gitx.LinkedWorktreeFS(gitDir); ok {
		worktree = wt
		if main != "" {
			name = filepath.Base(main)
		}
	}
	return name, worktree
}

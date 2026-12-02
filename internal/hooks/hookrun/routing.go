package hookrun

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type Routing struct {
	Profile            string
	WithholdPlacements bool
	state              *routing.State
	router             *routing.Router
}

func NewRouting(profile string, st *routing.State) *Routing {
	rt := &Routing{Profile: profile}
	if st != nil {
		s := *st
		rt.state, rt.router = &s, routing.NewRouter(s)
	}
	return rt
}

func LoadRouting(stateDir, profile string) *Routing {
	if st, ok, err := routing.Load(stateDir, profile); err == nil && ok {
		return NewRouting(profile, &st)
	}
	return NewRouting(profile, nil)
}

func (rt *Routing) Usable() bool { return rt != nil && rt.router != nil }

func (rt *Routing) GitHooks(gitDir string, now time.Time) bool {
	return rt.Usable() && gitDir != "" && rt.stampsCommits(rt.router.Route(locationOf(gitDir, gitx.RepositoryFS(gitDir)), now))
}
func (rt *Routing) stampsCommits(d routing.Decision) bool {
	t, ok := rt.state.Team(d.EnrollmentID)
	return d.Outcome == routing.Send && ok && t.Policy.GitHooks
}
func (rt *Routing) route(loc routing.Location, now time.Time) *dest {
	if !rt.Usable() {
		return &dest{loc: loc, d: routing.Decision{Outcome: routing.Drop}}
	}
	d := &dest{loc: loc, d: rt.router.Route(loc, now)}
	if d.d.Outcome == routing.Hold && d.d.EnrollmentID == "" && d.d.Reason == routing.ReasonNoDefault {
		if _, ok := routing.ConfirmedDefault(*rt.state); !ok {
			d.awaitState = rt.state.StateID
		}
	}
	return d
}
func (e Env) resolveRouted(ctx context.Context) (*Repo, error) {
	if !e.Routing.Usable() {
		return nil, ErrNotAdmitted
	}
	r, err := e.routeHere(ctx)
	if err != nil {
		return nil, err
	}
	if !r.dest.collected() {
		return nil, ErrNotAdmitted
	}
	if storeDir, err := project.StoreDir(e.StateDir, r.Root, r.GitDir); err != nil {
		return nil, err
	} else {
		r.Store = e.store(storeDir)
		return r, nil
	}
}
func (e Env) routeHere(ctx context.Context) (*Repo, error) {
	root, gitDir, id, remote, err := e.locate(ctx)
	if err != nil {
		return nil, err
	}
	r := &Repo{Root: root, GitDir: gitDir, Repository: id, Remote: remote, dest: e.Routing.route(locationOf(gitDir, id.Origin), e.Time())}
	r.Name, r.Worktree = CheckoutNames(root, gitDir)
	return r, nil
}
func (e Env) sandboxedGitRepo(ctx context.Context) *Repo {
	if e.Routing == nil || e.Routing.Usable() || !e.inSandbox() {
		return nil
	}
	root, gitDir, id, remote, err := e.locate(ctx)
	if err != nil || gitDir == "" {
		return nil
	}
	storeDir, err := project.StoreDir(e.StateDir, root, gitDir)
	if err != nil {
		storeDir = filepath.Join(gitDir, project.GitStoreDir)
	}
	r := &Repo{Root: root, GitDir: gitDir, Repository: id, Remote: remote, Store: e.store(storeDir)}
	r.Name, r.Worktree = CheckoutNames(root, gitDir)
	return r
}
func locationOf(gitDir, origin string) routing.Location {
	if gitDir != "" && routing.Owner(origin) != "" {
		return routing.Location{Kind: routing.Repository, Repository: origin}
	}
	return routing.Location{Kind: routing.OutsideGit}
}

type dest struct {
	loc        routing.Location
	d          routing.Decision
	awaitState string
}

func (d *dest) collected() bool {
	if d == nil || d.d.Outcome != routing.Send && d.d.Outcome != routing.Hold {
		return false
	}
	return d.d.EnrollmentID != "" || d.awaitState != "" || d.d.Reason != routing.ReasonNoDefault
}

func (r *Repo) Collected() bool {
	if r.dest != nil {
		return r.dest.collected()
	}
	return r.ProjectID != ""
}

func (r *Repo) RouteKey() string {
	if r.dest != nil {
		return r.dest.d.EnrollmentID
	}
	return r.ProjectID
}
func (r *Repo) routeSalt() string {
	if r.dest == nil {
		return ""
	}
	return "\x00" + r.RouteKey()
}

func (e Env) PolicyFor(r *Repo) config.Policy {
	if e.Routing == nil {
		return e.Policy
	}
	if r != nil && r.dest.collected() && e.Routing.Usable() {
		if t, ok := e.Routing.state.Team(r.dest.d.EnrollmentID); ok {
			return t.Policy
		}
	}
	return config.NoPolicy("", "")
}

func (e Env) RoutesWith(r *Repo, gitDir, origin string) bool {
	if e.Routing == nil {
		if gitDir == "" {
			return e.Policy.Global()
		}
		return e.Policy.Admits(config.Repository{Origin: origin})
	}
	if r == nil || !r.dest.collected() {
		return false
	}
	d := e.Routing.route(locationOf(gitDir, origin), e.Time())
	return d.collected() && d.d.EnrollmentID == r.dest.d.EnrollmentID
}

func (e Env) Routed(r *Repo, ev spool.Event) spool.Event {
	if e.Routing == nil || r == nil || r.dest == nil {
		return ev
	}
	return e.destine(ev, r.dest)
}
func (e Env) destine(ev spool.Event, d *dest) spool.Event {
	if ev.Account == "" && !ev.NoPerson {
		l := e.lane()
		ev.Account, ev.NoPerson = l.Account, l.NoPerson
	}
	ev.Profile, ev.Enrollment, ev.Repository, ev.AwaitState = e.Routing.Profile, d.d.EnrollmentID, config.Repository{}, d.awaitState
	if d.loc.Kind == routing.Repository {
		ev.Repository.Origin = d.loc.Repository
	}
	ev.Global = false
	delete(ev.Attrs, AttrProjectID)
	return ev
}

type Turns struct {
	ctx    context.Context
	env    Env
	admits map[string]bool
	dests  map[string]*dest
}

func (e Env) Turns(ctx context.Context) *Turns {
	return &Turns{ctx: ctx, env: e, admits: map[string]bool{}, dests: map[string]*dest{}}
}

func (t *Turns) Admits(cwd string) bool {
	if cwd == "" {
		return false
	}
	if t.env.Routing != nil {
		return t.dest(cwd).collected()
	}
	if ok, seen := t.admits[cwd]; seen {
		return ok
	}
	t.admits[cwd] = t.env.Admits(t.ctx, cwd)
	return t.admits[cwd]
}

func (t *Turns) RouteKey(cwd string) string {
	if d := t.dest(cwd); t.env.Routing != nil && cwd != "" && d.collected() {
		return d.d.EnrollmentID
	}
	return ""
}

func (t *Turns) Exclusive(r *Repo, cwd string) bool {
	if cwd == "" || (os.Getenv("GIT_DIR") != "" && cwd != t.env.Cwd) || !t.Admits(cwd) {
		return false
	}
	if t.env.Routing == nil {
		return true
	}
	return r != nil && r.dest != nil && t.RouteKey(cwd) == r.RouteKey()
}

func (t *Turns) Routed(r *Repo, cwd string, ev spool.Event) spool.Event {
	if t.env.Routing == nil || cwd == "" {
		return t.env.Routed(r, ev)
	}
	return t.env.destine(ev, t.dest(cwd))
}
func (t *Turns) dest(cwd string) *dest {
	if d, ok := t.dests[cwd]; ok {
		return d
	}
	d := &dest{loc: routing.Location{Kind: routing.Unknown}, d: routing.Decision{Outcome: routing.Drop}}
	if t.env.Routing.Usable() && cwd != "" {
		e := t.env
		e.Cwd = cwd
		if r, err := e.routeHere(t.ctx); err == nil {
			d = r.dest
		}
	}
	t.dests[cwd] = d
	return d
}

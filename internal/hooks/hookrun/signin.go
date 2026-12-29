package hookrun

import (
	"cmp"
	"context"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	signedOutNotice   = "Terma is signed out, so nothing from this session is collected. Run `terma setup` to sign in again."
	interruptedNotice = "Terma's sign-in was interrupted, so what it collects waits on this machine. Run `terma setup` to sign in again."
)

func SignedOutRouting(profile string, st routing.State) *Routing {
	return &Routing{Profile: profile, signedOut: routing.NewRouter(st)}
}

func (rt *Routing) Missed() bool { return rt != nil && rt.missed }

func (e Env) missSignedOut(ctx context.Context) {
	if e.collectsSignedOut(ctx) {
		e.Routing.missed = true
	}
}

func (e Env) collectsSignedOut(ctx context.Context) bool {
	if e.Routing == nil || e.Routing.signedOut == nil {
		return false
	}
	_, gitDir, id, _, err := e.locate(ctx)
	return err == nil && (&dest{d: e.Routing.signedOut.Route(locationOf(gitDir, id.Origin), e.Time())}).collected()
}

func (e Env) SignInNotice(ctx context.Context, source, cwd string) string {
	if e.Stdout == nil || source != "" && source != "startup" && source != "resume" {
		return ""
	}
	e.Cwd = cmp.Or(cwd, e.Cwd)
	if e.collectsSignedOut(ctx) {
		return signedOutNotice
	}
	if !e.Routing.Usable() || e.SignInInterrupted == nil || !e.SignInInterrupted() {
		return ""
	}
	if r, err := e.routeHere(ctx); err != nil || !r.dest.collected() {
		return ""
	}
	return interruptedNotice
}

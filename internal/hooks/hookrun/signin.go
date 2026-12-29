package hookrun

import (
	"cmp"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	signedOutNotice   = "Terma is signed out, so nothing from this session is collected. Run `terma setup` to sign in again."
	interruptedNotice = "Terma's sign-in was interrupted, so what it collects waits on this machine. Run `terma setup` to sign in again."
)

func SignedOutRouting(profile string, st routing.State) *Routing {
	return &Routing{Profile: profile, signedOut: &st}
}

func (e Env) SignInNotice(source, cwd string) string {
	if e.Stdout == nil || e.Routing == nil || source != "" && source != "startup" && source != "resume" {
		return ""
	}
	router, notice := e.Routing.router, interruptedNotice
	if e.Routing.signedOut != nil {
		router, notice = routing.NewRouter(*e.Routing.signedOut), signedOutNotice
	} else if router == nil || e.SignInInterrupted == nil || !e.SignInInterrupted() {
		return ""
	}
	loc := routing.Location{Kind: routing.OutsideGit}
	if _, gitDir, ok := gitx.LocateFS(cmp.Or(cwd, e.Cwd)); ok {
		loc = locationOf(gitDir, gitx.RepositoryFS(gitDir))
	}
	if d := (dest{d: router.Route(loc, e.Time())}); !d.collected() {
		return ""
	}
	return notice
}

package hookrun

import (
	"cmp"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func (e Env) OpenCoach(harness, sessionID, cwd string) (coach.Session, bool) {
	account := e.CoachAccount()
	if account == sendas.AccountUnreadable {
		return coach.Session{}, false
	}
	s, ok := coach.Open(e.StateDir, account, e.Getenv, harness, sessionID, e.Time())
	if ok {
		s.Scope = e.coachScope(cmp.Or(cwd, e.Cwd))
	}
	return s, ok
}

func (e Env) coachScope(cwd string) string {
	_, gitDir, ok := gitx.LocateFS(cwd)
	if !ok {
		if target, err := filepath.EvalSymlinks(cwd); err == nil {
			_, gitDir, _ = gitx.LocateFS(target)
		}
	}
	var id config.Repository
	if gitDir != "" {
		id.Origin = gitx.RepositoryFS(gitDir)
	}
	r := &Repo{ProjectID: e.Project}
	collected := false
	if e.Routing != nil {
		r.dest = e.Routing.route(locationOf(gitDir, id.Origin), e.Time())
		collected = r.dest.collected()
	} else {
		collected = e.Policy.Admits(id)
		if e.Policy.Global() {
			r.ProjectID = e.Policy.DefaultProjectID
		}
	}
	return strings.Join([]string{cmp.Or(id.Origin, commonGitDir(gitDir)), r.RouteKey(), strconv.FormatBool(collected)}, "\x00")
}

func commonGitDir(gitDir string) string {
	if gitDir == "" {
		return ""
	}
	common := gitx.CommonDirFS(gitDir)
	if target, err := filepath.EvalSymlinks(common); err == nil {
		return target
	}
	return common
}

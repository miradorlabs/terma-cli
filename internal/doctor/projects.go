package doctor

import (
	"cmp"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const KeyProjects = "projects"

type Routing struct {
	State              routing.State
	Err                error
	Missing            bool
	ActiveAccount      string
	ServerKey          bool
	SingleProjectLabel string
	Projects, Orgs     map[string]string
	Blocked            map[string]int
}

func (r Routing) label(t routing.Project) string {
	if t.Personal {
		return "Personal"
	}
	return ProjectName(r.Orgs[t.OrganizationID], cmp.Or(r.Projects[t.ProjectID], t.ProjectID))
}

func ProjectName(org, project string) string {
	first, _, _ := strings.Cut(org, " ")
	switch {
	case org == "" || project == org || strings.HasPrefix(project, first+" "):
		return project
	case strings.HasSuffix(org, " "+project) || genericProjects[strings.ToLower(project)]:
		return org
	}
	return org + " › " + project
}

var genericProjects = map[string]bool{"default": true, "general": true, "main": true, "project": true}

func (r Routing) setupFix() string {
	if r.ServerKey {
		return "TERMA_API_KEY=<the project's server key> terma setup"
	}
	return "terma setup"
}

func (r Routing) projectsFix() string {
	if r.ServerKey {
		return r.setupFix()
	}
	return "terma projects"
}

func (r Routing) unusable() bool {
	return r.Err != nil || r.Missing || r.ActiveAccount == "" || r.ActiveAccount == sendas.AccountUnreadable || r.State.Account != r.ActiveAccount
}

func ProjectsCheck(r Routing, now time.Time) Check {
	switch {
	case r.Err != nil:
		return Check{Status: Fail, Detail: "this machine's routing state cannot be read, so nothing is sent: " + r.Err.Error(), Fix: r.setupFix()}
	case r.Missing:
		return Check{Status: Fail, Detail: "this profile has no routing state, so nothing is sent", Fix: r.setupFix()}
	case r.ActiveAccount == "":
		return Check{Status: Fail, Detail: "not signed in, so this profile's routing state is inactive and nothing is sent", Fix: r.setupFix()}
	case r.ActiveAccount == sendas.AccountUnreadable:
		return Check{Status: Fail, Detail: "this profile's sign-in and account cannot be read or paired, so nothing is sent", Fix: r.setupFix()}
	case r.State.Account != r.ActiveAccount:
		return Check{Status: Fail, Detail: "this profile's routing state belongs to another account, so nothing is sent", Fix: r.setupFix()}
	case len(r.State.Projects) == 0:
		return Check{Status: Warn, Detail: "no project is ticked, so nothing is collected", Fix: r.projectsFix()}
	}
	var parts, failing, warning []string
	var signInFix, failFix, warnFix string
	for _, t := range r.State.Projects {
		st := t.StateAt(now)
		parts = append(parts, r.label(t)+" ("+words(string(st))+")")
		switch st {
		case routing.Suspended, routing.Refused:
			failing = append(failing, r.label(t)+" is "+words(string(st))+" ("+refusalWords(t.LastError)+"), and "+pick(st == routing.Refused, "is skipped", "blocks what it lists"))
			if r.ServerKey {
				failFix = cmp.Or(failFix, r.setupFix())
			} else {
				failFix = cmp.Or(failFix, "terma projects --release "+quoteWord(cmp.Or(r.Projects[t.ProjectID], t.ProjectID))+" (or wait for its policy to come back)")
			}
		case routing.SignInNeeded:
			warning = append(warning, r.label(t)+" needs you to sign in again, and blocks what it lists")
			signInFix = r.setupFix()
		case routing.Expired:
			warning = append(warning, r.label(t)+"'s policy has not been refreshed for over a week, so it blocks what it lists")
			warnFix = cmp.Or(warnFix, "check the network; the relay refreshes it every minute")
		}
	}
	fix := cmp.Or(signInFix, failFix, warnFix)
	switch {
	case len(failing) > 0:
		return Check{Status: Fail, Detail: strings.Join(append(failing, warning...), "; "), Fix: fix}
	case len(warning) > 0:
		return Check{Status: Warn, Detail: strings.Join(warning, "; "), Fix: fix}
	}
	return Check{Status: Pass, Detail: strings.Join(parts, ", ")}
}

func words(s string) string { return strings.ReplaceAll(s, "_", " ") }

func quoteWord(s string) string {
	if s == "" || strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("._/@:=-", r)
	}) {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

func refusalWords(c routing.ErrorClass) string {
	switch c {
	case routing.OrgAccessLost:
		return "you no longer have access to its organization"
	case routing.Terminal:
		return "its organization says the project is gone"
	}
	return "its refreshes were refused"
}

func RoutedRepository(r Routing, gitDir string, repoErr error, now time.Time) (Check, *routing.Project) {
	if repoErr != nil {
		return Check{Status: Fail, Detail: repoErr.Error()}, nil
	}
	if r.unusable() {
		return Check{Status: Fail, Detail: "nothing is sent without a usable routing state", Fix: r.setupFix()}, nil
	}
	loc, where := routing.Location{Kind: routing.OutsideGit}, "this folder"
	if origin := gitx.RepositoryFS(gitDir); gitDir != "" && routing.Owner(origin) != "" {
		loc, where = routing.Location{Kind: routing.Repository, Repository: origin}, origin
	}
	d := routing.NewRouter(r.State).Route(loc, now)
	project, hasProject := r.State.Project(d.EnrollmentID)
	switch {
	case d.Outcome == routing.Send && hasProject:
		detail := where + " goes to " + r.label(project)
		if d.Entry != "" && routing.Normalize(d.Entry) != routing.Normalize(where) {
			detail += " (" + d.Entry + ")"
		}
		return Check{Status: Pass, Detail: detail}, &project
	case hasProject && d.Blocked == routing.SignInNeeded:
		return Check{Status: Warn, Detail: where + " is held: " + r.label(project) + " would collect it, but needs you to sign in again", Fix: r.setupFix()}, nil
	case hasProject && (d.Blocked == routing.Suspended || d.Blocked == routing.Refused):
		return Check{Status: Warn, Detail: where + " is held: " + r.label(project) + " would collect it, but is " + words(string(d.Blocked)) + " (" + refusalWords(project.LastError) + ")", Fix: r.projectsFix()}, nil
	case hasProject:
		return Check{Status: Warn, Detail: where + " is held: " + r.label(project) + " would collect it, but is " + words(string(d.Blocked)), Fix: r.projectsFix()}, nil
	case len(r.State.Projects) == 1 && r.State.Projects[0].Policy.Unset:
		return Check{Status: Warn, Detail: cmp.Or(r.SingleProjectLabel, r.label(r.State.Projects[0])) + " has no collection policy", Fix: NoPolicyStep}, nil
	}
	return Check{Status: Warn, Detail: where + ": no ticked project collects it, so nothing here is collected"}, nil
}

func routedProjectID(r Routing, project *routing.Project, now time.Time) string {
	if project != nil {
		return project.ProjectID
	}
	if r.unusable() || len(r.State.Projects) == 0 {
		return ""
	}
	for _, t := range r.State.Projects {
		if t.StateAt(now) == routing.Active {
			return t.ProjectID
		}
	}
	return r.State.Projects[0].ProjectID
}

func (d *run) collectionChecks(timed func(key, name string, fn func() Check)) {
	if d.env.Routing != nil {
		r := *d.env.Routing
		now := time.Now()
		timed(KeyProjects, "projects", func() Check { return ProjectsCheck(r, now) })
		timed(KeyProject, "repository collected", func() Check {
			c, project := RoutedRepository(r, d.env.GitDir, d.env.RepoErr, now)
			d.project, d.admitted = project, c.Status == Pass
			if project != nil {
				d.pol = project.Policy
			} else {
				d.pol = config.Policy{}
			}
			d.projectID = routedProjectID(r, project, now)
			return c
		})
		return
	}
	d.pol = d.cfg.Policy.InForce(d.cfg.OrganizationID, d.cfg.AuthURL)
	timed(KeyProject, "repository collected", func() Check {
		if d.env.RepoErr == nil && d.pol.Global() {
			return unlessCaptureOff(d.pol, Check{Status: Pass, Detail: "every session, in global mode: " + GlobalDestination(d.cfg)})
		}
		c := RepositoryCheck(d.pol, ProjectLabel(d.cfg), d.env.GitDir, d.env.RepoErr)
		d.admitted = c.Status == Pass
		return unlessCaptureOff(d.pol, c)
	})
	d.projectID = cmp.Or(d.cfg.ProjectID, d.cfg.Policy.ProjectID)
}

func (d *run) judgeCommitHooks(now time.Time) CommitHooks {
	if d.env.Routing != nil {
		return judgeCommitHooks(d.env.GitDir, d.project != nil && d.project.Policy.GitHooks, d.project != nil)
	}
	return JudgeCommitHooks(d.env.GitDir, d.pol, now)
}

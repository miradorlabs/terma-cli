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

const KeyTeams = "teams"

type Routing struct {
	State           routing.State
	Err             error
	Missing         bool
	ActiveAccount   string
	ServerKey       bool
	SingleTeamLabel string
	Teams, Orgs     map[string]string
	Blocked         map[string]int
}

func (r Routing) label(t routing.Team) string {
	if t.Personal {
		return "Personal"
	}
	return TeamName(r.Orgs[t.OrganizationID], cmp.Or(r.Teams[t.TeamID], t.TeamID))
}

func TeamName(org, team string) string {
	first, _, _ := strings.Cut(org, " ")
	switch {
	case org == "" || team == org || strings.HasPrefix(team, first+" "):
		return team
	case strings.HasSuffix(org, " "+team) || genericTeams[strings.ToLower(team)]:
		return org
	}
	return org + " › " + team
}

var genericTeams = map[string]bool{"default": true, "general": true, "main": true, "team": true}

func (r Routing) setupFix() string {
	if r.ServerKey {
		return "TERMA_API_KEY=<the project's server key> terma setup"
	}
	return "terma setup"
}

func (r Routing) teamsFix() string {
	if r.ServerKey {
		return r.setupFix()
	}
	return "terma projects"
}

func (r Routing) unusable() bool {
	return r.Err != nil || r.Missing || r.ActiveAccount == "" || r.ActiveAccount == sendas.AccountUnreadable || r.State.Account != r.ActiveAccount
}

func TeamsCheck(r Routing, now time.Time) Check {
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
	case len(r.State.Teams) == 0:
		return Check{Status: Warn, Detail: "no project is ticked, so nothing is collected", Fix: r.teamsFix()}
	}
	var parts, failing, warning []string
	var signInFix, failFix, warnFix string
	for _, t := range r.State.Teams {
		st := t.StateAt(now)
		parts = append(parts, r.label(t)+" ("+words(string(st))+")")
		switch st {
		case routing.Suspended, routing.Refused:
			failing = append(failing, r.label(t)+" is "+words(string(st))+" ("+refusalWords(t.LastError)+"), and "+pick(st == routing.Refused, "is skipped", "blocks what it lists"))
			if r.ServerKey {
				failFix = cmp.Or(failFix, r.setupFix())
			} else {
				failFix = cmp.Or(failFix, "terma projects --release "+quoteWord(cmp.Or(r.Teams[t.TeamID], t.TeamID))+" (or wait for its policy to come back)")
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

func RoutedRepository(r Routing, gitDir string, repoErr error, now time.Time) (Check, *routing.Team) {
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
	team, hasTeam := r.State.Team(d.EnrollmentID)
	switch {
	case d.Outcome == routing.Send && hasTeam:
		detail := where + " goes to " + r.label(team)
		if d.Entry != "" && routing.Normalize(d.Entry) != routing.Normalize(where) {
			detail += " (" + d.Entry + ")"
		}
		return Check{Status: Pass, Detail: detail}, &team
	case hasTeam && d.Blocked == routing.SignInNeeded:
		return Check{Status: Warn, Detail: where + " is held: " + r.label(team) + " would collect it, but needs you to sign in again", Fix: r.setupFix()}, nil
	case hasTeam && (d.Blocked == routing.Suspended || d.Blocked == routing.Refused):
		return Check{Status: Warn, Detail: where + " is held: " + r.label(team) + " would collect it, but is " + words(string(d.Blocked)) + " (" + refusalWords(team.LastError) + ")", Fix: r.teamsFix()}, nil
	case hasTeam:
		return Check{Status: Warn, Detail: where + " is held: " + r.label(team) + " would collect it, but is " + words(string(d.Blocked)), Fix: r.teamsFix()}, nil
	case len(r.State.Teams) == 1 && r.State.Teams[0].Policy.Unset:
		return Check{Status: Warn, Detail: cmp.Or(r.SingleTeamLabel, r.label(r.State.Teams[0])) + " has no collection policy", Fix: NoPolicyStep}, nil
	}
	return Check{Status: Warn, Detail: where + ": no ticked project collects it, so nothing here is collected"}, nil
}

func routedProjectID(r Routing, team *routing.Team, now time.Time) string {
	if team != nil {
		return team.TeamID
	}
	if r.unusable() || len(r.State.Teams) == 0 {
		return ""
	}
	for _, t := range r.State.Teams {
		if t.StateAt(now) == routing.Active {
			return t.TeamID
		}
	}
	return r.State.Teams[0].TeamID
}

func (d *run) collectionChecks(timed func(key, name string, fn func() Check)) {
	if d.env.Routing != nil {
		r := *d.env.Routing
		now := time.Now()
		timed(KeyTeams, "projects", func() Check { return TeamsCheck(r, now) })
		timed(KeyProject, "repository collected", func() Check {
			c, team := RoutedRepository(r, d.env.GitDir, d.env.RepoErr, now)
			d.team, d.admitted = team, c.Status == Pass
			if team != nil {
				d.pol = team.Policy
			} else {
				d.pol = config.Policy{}
			}
			d.projectID = routedProjectID(r, team, now)
			return c
		})
		return
	}
	d.pol = d.cfg.Policy.InForce(d.cfg.OrganizationID, d.cfg.AuthURL)
	timed(KeyProject, "repository collected", func() Check {
		if d.env.RepoErr == nil && d.pol.Global() {
			return unlessCaptureOff(d.pol, Check{Status: Pass, Detail: "every session, in global mode: " + GlobalDestination(d.cfg)})
		}
		c := RepositoryCheck(d.pol, TeamLabel(d.cfg), d.env.GitDir, d.env.RepoErr)
		d.admitted = c.Status == Pass
		return unlessCaptureOff(d.pol, c)
	})
	d.projectID = cmp.Or(d.cfg.ProjectID, d.cfg.Policy.TeamID)
}

func (d *run) judgeCommitHooks(now time.Time) CommitHooks {
	if d.env.Routing != nil {
		return judgeCommitHooks(d.env.GitDir, d.team != nil && d.team.Policy.GitHooks, d.team != nil)
	}
	return JudgeCommitHooks(d.env.GitDir, d.pol, now)
}

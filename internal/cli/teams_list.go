package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type teamsView struct {
	Projects       []teamRow    `json:"projects"`
	Unlisted       string       `json:"unlisted,omitempty"`
	Overlaps       []overlapRow `json:"overlaps"`
	Order          []string     `json:"order,omitempty"`
	Changes        []string     `json:"changes,omitempty"`
	Warnings       []string     `json:"warnings,omitempty"`
	organizationID string
	state          routing.State
}

type teamRow struct {
	ID           string             `json:"id"`
	Name         string             `json:"name,omitempty"`
	Description  string             `json:"description,omitempty"`
	Default      bool               `json:"default"`
	Selected     bool               `json:"selected"`
	EnrollmentID string             `json:"enrollment_id,omitempty"`
	State        routing.TeamState  `json:"state,omitempty"`
	LastError    routing.ErrorClass `json:"last_error,omitempty"`
	Entries      []string           `json:"entries,omitempty"`
	Collects     string             `json:"collects"`
	GitHooks     bool               `json:"git_hooks,omitempty"`
	Unreadable   string             `json:"unreadable,omitempty"`
	Note         string             `json:"note,omitempty"`
}

type overlapRow struct {
	Entry string `json:"entry"`
	Team  string `json:"project"`
	Other string `json:"other"`
}

const (
	listLimit           = 4
	personalCollects    = "every session no other ticked project collects, including sessions outside git"
	orgInaccessibleNote = "you no longer have access to this workspace"
	defaultLabel        = "Default"
)

func collectsSummary(pol config.Policy, personal bool) string {
	switch {
	case pol.Global() && personal:
		return personalCollects
	case pol.Global(), pol.Unset, len(pol.Repositories) == 0:
		return "nothing until repositories are chosen for it"
	}
	return strings.Join(pol.Repositories, ", ")
}

func (app *App) listTeams(ctx context.Context, cfg *config.Config, st routing.State) teamsView {
	client, err := app.teamsAPIClient(cfg, st.Account)
	return app.listTeamsWithClient(ctx, cfg, st, client, err)
}

func (app *App) listTeamsWithClient(ctx context.Context, cfg *config.Config, st routing.State, client *api.Client, clientErr error) teamsView {
	v := teamsView{Projects: []teamRow{}}
	names := loadTeamNames(app.stateDir, cfg.ProfileName)
	var org organization
	if clientErr == nil {
		org, clientErr = personalOrganization(ctx, client)
	}
	if clientErr != nil {
		v.Unlisted = clientErr.Error()
	} else {
		v.organizationID = org.ID
		listed := app.fetchTeams(ctx, client, cfg.AuthURL, org.ID)
		switch {
		case orgNotAccessibleErr(listed.err):
			v.Unlisted = orgInaccessibleNote
		case listed.err != nil:
			v.Unlisted = "your projects could not be listed: " + listed.err.Error()
		}
		for _, p := range listed.teams {
			names.team(p.ID, p.Name)
			if teamNotFound(p.err) {
				continue
			}
			personal := p.IsDefault || p.policy.Default
			t := teamRow{ID: p.ID, Name: p.Name, Description: p.Description, Default: personal}
			switch {
			case orgNotAccessibleErr(p.err):
				t.Unreadable, t.Collects = orgInaccessibleNote, "its policy could not be read"
			case p.err != nil:
				t.Unreadable, t.Collects = p.err.Error(), "its policy could not be read"
			default:
				t.Entries, t.Collects, t.GitHooks = p.policy.Repositories, collectsSummary(p.policy, personal), p.policy.GitHooks
			}
			v.Projects = append(v.Projects, t)
		}
	}
	names.save(app.stateDir, cfg.ProfileName)
	v.mergeState(st, names, time.Now())
	return v
}

type listedOrg struct {
	err   error
	teams []listedTeam
}
type listedTeam struct {
	project
	policy config.Policy
	err    error
}

func (app *App) fetchTeams(ctx context.Context, client *api.Client, authURL, organizationID string) listedOrg {
	var out listedOrg
	projects, err := fetchProjects(ctx, client, organizationID)
	if out.err = err; err != nil {
		return out
	}
	slots := make(chan struct{}, listLimit)
	out.teams = make([]listedTeam, len(projects))
	var wg sync.WaitGroup
	for j, p := range projects {
		team := &out.teams[j]
		team.project = p
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				team.policy, team.err = fetchTeamPolicy(ctx, client, authURL, organizationID, p.ID)
			case <-ctx.Done():
				team.err = ctx.Err()
			}
		})
	}
	wg.Wait()
	return out
}

func (app *App) teamsAPIClient(cfg *config.Config, account string) (*api.Client, error) {
	if cfg.APIKey != "" || cfg.ServerKeySignIn || account == sendas.NoPersonLane {
		return nil, errServerKeyTeams
	}
	cred, err := auth.LoadCredential(app.dir, cfg.ProfileName)
	switch {
	case errors.Is(err, auth.ErrNotLoggedIn):
		return nil, errors.New(app.notSignedIn())
	case err != nil:
		return nil, err
	case account != "" && cred.Account() != account:
		return nil, fmt.Errorf("%w: stored sign-in belongs to another account — run `terma setup`", routing.ErrAccountMismatch)
	}
	return api.New(cfg, api.Options{Version: app.version, Credential: cred})
}

func fetchTeamPolicy(ctx context.Context, client *api.Client, authURL, organizationID, teamID string) (config.Policy, error) {
	pol, err := client.TeamPolicy(ctx, teamID)
	if err != nil {
		return config.Policy{}, err
	}
	pol.OrganizationID, pol.AuthURL, pol.TeamID = organizationID, authURL, teamID
	if pol.Global() && config.PolicyStub() == "" {
		pol.DefaultProjectID = teamID
	}
	return pol, nil
}

func (v *teamsView) mergeState(st routing.State, names teamNames, now time.Time) {
	for j := range v.Projects {
		t := &v.Projects[j]
		t.Selected, t.EnrollmentID, t.State, t.LastError = false, "", "", ""
	}
	for _, t := range st.Teams {
		i := slices.IndexFunc(v.Projects, func(r teamRow) bool { return r.ID == t.TeamID })
		if i < 0 {
			v.Projects = append(v.Projects, teamRow{ID: t.TeamID, Name: names.Teams[t.TeamID], Default: t.Personal, Entries: t.Policy.Repositories,
				Collects: collectsSummary(t.Policy, t.Personal), GitHooks: t.Policy.GitHooks, Note: "not listed for you now"})
			i = len(v.Projects) - 1
		}
		row := &v.Projects[i]
		row.Selected, row.EnrollmentID, row.State, row.LastError = true, t.EnrollmentID, t.StateAt(now), t.LastError
	}
	v.Overlaps, v.Order = overlapRows(st, names), nil
	if len(v.Overlaps) > 0 {
		for _, t := range routing.Order(st) {
			v.Order = append(v.Order, teamLabel(names, t)+" — "+doctor.PolicyAge(t))
		}
	}
	slices.SortStableFunc(v.Projects, func(a, b teamRow) int {
		switch {
		case a.Default == b.Default:
			return 0
		case a.Default:
			return -1
		}
		return 1
	})
}

func overlapRows(st routing.State, names teamNames) []overlapRow {
	var out []overlapRow
	for _, o := range routing.Overlaps(st) {
		out = append(out, overlapRow{Entry: o.Entry, Team: teamLabel(names, o.Winner), Other: teamLabel(names, o.Other)})
	}
	return out
}

func (v *teamsView) findTeam(teamID string) *teamRow {
	if i := slices.IndexFunc(v.Projects, func(r teamRow) bool { return r.ID == teamID }); i >= 0 {
		return &v.Projects[i]
	}
	return nil
}

func teamNotFound(err error) bool {
	e, ok := errors.AsType[*api.Error](err)
	return ok && e.ProjectNotFound()
}
func orgNotAccessibleErr(err error) bool {
	e, ok := errors.AsType[*api.Error](err)
	return ok && e.OrgNotAccessible()
}

func teamLabel(names teamNames, t routing.Team) string {
	if t.Personal {
		return cmp.Or(names.Teams[t.TeamID], defaultLabel)
	}
	return cmp.Or(names.Teams[t.TeamID], t.TeamID)
}

func sendingTo(labels []string) string { return strings.Join(labels, ", ") }

type teamNames struct {
	Teams   map[string]string `json:"teams"`
	changed bool
}

func teamNamesPath(stateDir, profile string) (string, bool) {
	if stateDir == "" || profile == "" || profile != filepath.Base(profile) {
		return "", false
	}
	return filepath.Join(stateDir, "team-names", profile+".json"), true
}

func loadTeamNames(stateDir, profile string) teamNames {
	n := teamNames{Teams: map[string]string{}}
	if path, ok := teamNamesPath(stateDir, profile); ok {
		var raw teamNames
		if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &raw) == nil {
			maps.Copy(n.Teams, raw.Teams)
		}
	}
	return n
}

func (n *teamNames) set(m map[string]string, id, name string) {
	if id != "" && name != "" && m[id] != name {
		m[id], n.changed = name, true
	}
}
func (n *teamNames) team(id, name string) { n.set(n.Teams, id, name) }
func (n teamNames) save(stateDir, profile string) {
	if path, ok := teamNamesPath(stateDir, profile); n.changed && ok && os.MkdirAll(filepath.Dir(path), 0o700) == nil {
		if b, err := json.MarshalIndent(n, "", "  "); err == nil {
			_ = config.WriteFileAtomic(path, b, 0o600)
		}
	}
}

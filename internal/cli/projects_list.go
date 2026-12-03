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

type projectsView struct {
	Organizations []orgRow     `json:"organizations"`
	Unlisted      string       `json:"unlisted,omitempty"`
	Overlaps      []overlapRow `json:"overlaps"`
	Order         []string     `json:"order,omitempty"`
	Changes       []string     `json:"changes,omitempty"`
	Warnings      []string     `json:"warnings,omitempty"`
	state         routing.State
}

type orgRow struct {
	ID           string       `json:"id"`
	Name         string       `json:"name,omitempty"`
	Type         string       `json:"type,omitempty"`
	Inaccessible bool         `json:"inaccessible,omitempty"`
	Note         string       `json:"note,omitempty"`
	Projects     []projectRow `json:"projects"`
}

type projectRow struct {
	ID           string               `json:"id"`
	Name         string               `json:"name,omitempty"`
	Description  string               `json:"description,omitempty"`
	Selected     bool                 `json:"selected"`
	EnrollmentID string               `json:"enrollment_id,omitempty"`
	State        routing.ProjectState `json:"state,omitempty"`
	LastError    routing.ErrorClass   `json:"last_error,omitempty"`
	Entries      []string             `json:"entries,omitempty"`
	Collects     string               `json:"collects"`
	GitHooks     bool                 `json:"git_hooks,omitempty"`
	Unreadable   string               `json:"unreadable,omitempty"`
}

type overlapRow struct {
	Entry   string `json:"entry"`
	Project string `json:"project"`
	Other   string `json:"other"`
}

const (
	listLimit           = 4
	personalCollects    = "everything no ticked organization collects"
	orgInaccessibleNote = "you no longer have access to this organization"
)

func collectsSummary(pol config.Policy, personal bool) string {
	switch {
	case pol.Global() && personal:
		return personalCollects
	case pol.Global(), pol.Unset, len(pol.Repositories) == 0:
		return "nothing until an admin chooses repositories"
	}
	return strings.Join(pol.Repositories, ", ")
}

func (app *App) listProjects(ctx context.Context, cfg *config.Config, st routing.State) projectsView {
	client, err := app.projectsAPIClient(cfg, st.Account)
	return app.listProjectsWithClient(ctx, cfg, st, client, err)
}

func (app *App) listProjectsWithClient(ctx context.Context, cfg *config.Config, st routing.State, client *api.Client, clientErr error) projectsView {
	var v projectsView
	names := loadProjectNames(app.stateDir, cfg.ProfileName)
	var orgs []organization
	if clientErr == nil {
		orgs, clientErr = fetchOrganizations(ctx, client)
	}
	if clientErr != nil {
		v.Unlisted = clientErr.Error()
	}
	for i, listed := range app.fetchProjects(ctx, client, cfg.AuthURL, orgs) {
		o := orgs[i]
		row := orgRow{ID: o.ID, Name: o.Name, Type: o.Type}
		names.org(o.ID, o.Name)
		switch {
		case orgNotAccessibleErr(listed.err):
			row.Inaccessible, row.Note = true, orgInaccessibleNote
		case listed.err != nil:
			row.Note = "its projects could not be listed: " + listed.err.Error()
		}
		for _, p := range listed.projects {
			names.project(p.ID, p.Name)
			if projectNotFound(p.err) {
				continue
			}
			t := projectRow{ID: p.ID, Name: p.Name, Description: p.Description}
			switch {
			case orgNotAccessibleErr(p.err):
				row.Inaccessible, row.Note, t.Unreadable, t.Collects = true, orgInaccessibleNote, orgInaccessibleNote, "its policy could not be read"
			case p.err != nil:
				t.Unreadable, t.Collects = p.err.Error(), "its policy could not be read"
			default:
				t.Entries, t.Collects, t.GitHooks = p.policy.Repositories, collectsSummary(p.policy, o.Type == "personal"), p.policy.GitHooks
			}
			row.Projects = append(row.Projects, t)
		}
		v.Organizations = append(v.Organizations, row)
	}
	names.save(app.stateDir, cfg.ProfileName)
	v.mergeState(st, names, time.Now())
	return v
}

type listedOrg struct {
	err      error
	projects []listedProject
}
type listedProject struct {
	project
	policy config.Policy
	err    error
}

func (app *App) fetchProjects(ctx context.Context, client *api.Client, authURL string, orgs []organization) []listedOrg {
	out := make([]listedOrg, len(orgs))
	slots := make(chan struct{}, listLimit)
	run := func(fn func() error) error {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			return fn()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var wg sync.WaitGroup
	for i, o := range orgs {
		org := &out[i]
		wg.Go(func() {
			var projects []project
			if org.err = run(func() (err error) { projects, err = fetchProjects(ctx, client, o.ID); return err }); org.err != nil {
				return
			}
			org.projects = make([]listedProject, len(projects))
			for j, p := range projects {
				project := &org.projects[j]
				project.project = p
				wg.Go(func() {
					project.err = run(func() (err error) {
						project.policy, err = fetchProjectPolicy(ctx, client, authURL, o.ID, p.ID)
						return err
					})
				})
			}
		})
	}
	wg.Wait()
	return out
}

func (app *App) projectsAPIClient(cfg *config.Config, account string) (*api.Client, error) {
	if cfg.APIKey != "" || cfg.ServerKeySignIn || account == sendas.NoPersonLane {
		return nil, errServerKeyProjects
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

func fetchProjectPolicy(ctx context.Context, client *api.Client, authURL, organizationID, projectID string) (config.Policy, error) {
	pol, err := client.ProjectPolicy(ctx, projectID)
	if err != nil {
		return config.Policy{}, err
	}
	pol.OrganizationID, pol.AuthURL, pol.ProjectID = organizationID, authURL, projectID
	if pol.Global() && config.PolicyStub() == "" {
		pol.DefaultProjectID = projectID
	}
	return pol, nil
}

func (v *projectsView) mergeState(st routing.State, names projectNames, now time.Time) {
	for i := range v.Organizations {
		for j := range v.Organizations[i].Projects {
			t := &v.Organizations[i].Projects[j]
			t.Selected, t.EnrollmentID, t.State, t.LastError = false, "", "", ""
		}
	}
	for _, t := range st.Projects {
		org := v.org(t.OrganizationID, names)
		i := slices.IndexFunc(org.Projects, func(r projectRow) bool { return r.ID == t.ProjectID })
		if i < 0 {
			org.Projects = append(org.Projects, projectRow{ID: t.ProjectID, Name: names.Projects[t.ProjectID], Entries: t.Policy.Repositories, Collects: collectsSummary(t.Policy, t.Personal), GitHooks: t.Policy.GitHooks})
			i = len(org.Projects) - 1
		}
		row := &org.Projects[i]
		row.Selected, row.EnrollmentID, row.State, row.LastError = true, t.EnrollmentID, t.StateAt(now), t.LastError
		if t.Personal && org.Type == "" {
			org.Type = "personal"
		}
	}
	v.Overlaps, v.Order = overlapRows(st, names), nil
	if len(v.Overlaps) > 0 {
		for _, t := range routing.Order(st) {
			v.Order = append(v.Order, projectLabel(names, t)+" — "+doctor.PolicyAge(t))
		}
	}
	orgRank := func(o orgRow) int {
		if o.Type == "personal" {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(v.Organizations, func(a, b orgRow) int { return cmp.Compare(orgRank(a), orgRank(b)) })
}

func (v *projectsView) org(id string, names projectNames) *orgRow {
	if i := slices.IndexFunc(v.Organizations, func(o orgRow) bool { return o.ID == id }); i >= 0 {
		return &v.Organizations[i]
	}
	v.Organizations = append(v.Organizations, orgRow{ID: id, Name: names.Orgs[id], Note: "not listed for you now"})
	return &v.Organizations[len(v.Organizations)-1]
}

func overlapRows(st routing.State, names projectNames) []overlapRow {
	var out []overlapRow
	for _, o := range routing.Overlaps(st) {
		out = append(out, overlapRow{Entry: o.Entry, Project: projectLabel(names, o.Winner), Other: projectLabel(names, o.Other)})
	}
	return out
}

func (v *projectsView) findProject(orgID, projectID string) *projectRow {
	if oi := slices.IndexFunc(v.Organizations, func(o orgRow) bool { return o.ID == orgID }); oi >= 0 {
		if ti := slices.IndexFunc(v.Organizations[oi].Projects, func(r projectRow) bool { return r.ID == projectID }); ti >= 0 {
			return &v.Organizations[oi].Projects[ti]
		}
	}
	return nil
}

func projectNotFound(err error) bool {
	e, ok := errors.AsType[*api.Error](err)
	return ok && e.ProjectNotFound()
}
func orgNotAccessibleErr(err error) bool {
	e, ok := errors.AsType[*api.Error](err)
	return ok && e.OrgNotAccessible()
}

func projectLabel(names projectNames, t routing.Project) string {
	if t.Personal {
		return personalLabel
	}
	return orgProjectLabel(names.Orgs[t.OrganizationID], cmp.Or(names.Projects[t.ProjectID], t.ProjectID))
}

func sendingTo(projects []orgProject) string {
	var orgs []string
	byOrg := map[string][]string{}
	personal := false
	for _, t := range projects {
		if t.personal {
			personal = true
			continue
		}
		if _, ok := byOrg[t.org]; !ok {
			orgs = append(orgs, t.org)
		}
		byOrg[t.org] = append(byOrg[t.org], t.project)
	}
	lines := make([]string, 0, len(orgs)+1)
	for _, o := range orgs {
		lines = append(lines, o+" › "+strings.Join(byOrg[o], ", "))
	}
	if personal {
		lines = append(lines, "You › "+personalLabel)
	}
	return strings.Join(lines, "\n")
}

type orgProject struct {
	org, project string
	personal     bool
}

func orgProjectLabel(org, project string) string { return doctor.ProjectName(org, project) }

type projectNames struct {
	Projects map[string]string `json:"projects"`
	Orgs     map[string]string `json:"organizations"`
	changed  bool
}

func projectNamesPath(stateDir, profile string) (string, bool) {
	if stateDir == "" || profile == "" || profile != filepath.Base(profile) {
		return "", false
	}
	return filepath.Join(stateDir, "project-names", profile+".json"), true
}

func loadProjectNames(stateDir, profile string) projectNames {
	n := projectNames{Projects: map[string]string{}, Orgs: map[string]string{}}
	if path, ok := projectNamesPath(stateDir, profile); ok {
		var raw projectNames
		if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &raw) == nil {
			maps.Copy(n.Projects, raw.Projects)
			maps.Copy(n.Orgs, raw.Orgs)
		}
	}
	return n
}

func (n *projectNames) set(m map[string]string, id, name string) {
	if id != "" && name != "" && m[id] != name {
		m[id], n.changed = name, true
	}
}
func (n *projectNames) project(id, name string) { n.set(n.Projects, id, name) }
func (n *projectNames) org(id, name string)     { n.set(n.Orgs, id, name) }
func (n projectNames) save(stateDir, profile string) {
	if path, ok := projectNamesPath(stateDir, profile); n.changed && ok && os.MkdirAll(filepath.Dir(path), 0o700) == nil {
		if b, err := json.MarshalIndent(n, "", "  "); err == nil {
			_ = config.WriteFileAtomic(path, b, 0o600)
		}
	}
}

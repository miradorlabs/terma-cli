package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/api"
)

type workspace struct {
	org           organization
	project       project
	otherOrgs     int
	otherProjects int
}

const (
	nothingSetUp  = "Nothing was set up."
	olderLeftAsIs = "The previous terma's setup on this machine was left as it was, but this version does not record with it until `terma setup` succeeds."
)

type incompatibleError struct{ msg string }

func (e *incompatibleError) Error() string { return e.msg }

func (app *App) nothingWasSetUp(err error) error {
	e, ok := errors.AsType[*incompatibleError](err)
	if !ok {
		return err
	}
	msg := e.msg + " " + nothingSetUp
	if len(app.oldStateLeftovers()) > 0 {
		msg += " " + olderLeftAsIs
	}
	return &incompatibleError{msg}
}

var (
	errNoPersonalWorkspace = &incompatibleError{"this account has no personal workspace yet: sign in to Terma on the web to create it, then run `terma setup` again."}
	errNoDefaultProject    = &incompatibleError{"your personal workspace has no default project yet: sign in to Terma on the web to finish creating it, then run `terma setup` again."}
	errManyPersonal        = &incompatibleError{"this account is not compatible with this version of Terma CLI: it has more than one personal workspace, which should not happen. Contact Terma support."}
	errManyDefaultProjects = &incompatibleError{"this account is not compatible with this version of Terma CLI: its personal workspace has more than one default project, which should not happen. Contact Terma support."}
)

func personalOrganization(orgs []organization) (organization, error) {
	var found []organization
	for _, o := range orgs {
		if strings.EqualFold(o.Type, "personal") {
			found = append(found, o)
		}
	}
	switch len(found) {
	case 0:
		return organization{}, errNoPersonalWorkspace
	case 1:
		return found[0], nil
	}
	return organization{}, errManyPersonal
}

func defaultProject(projects []project) (project, error) {
	var found []project
	for _, p := range projects {
		if p.IsDefault {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return project{}, errNoDefaultProject
	case 1:
		return found[0], nil
	}
	return project{}, errManyDefaultProjects
}

func (ws workspace) routingNotice() string {
	var also []string
	if ws.otherOrgs > 0 {
		also = append(also, fmt.Sprintf("belong to %d other organization%s", ws.otherOrgs, plural(ws.otherOrgs)))
	}
	if ws.otherProjects > 0 {
		also = append(also, fmt.Sprintf("have %d other project%s in your personal workspace", ws.otherProjects, plural(ws.otherProjects)))
	}
	if len(also) == 0 {
		return ""
	}
	notice := "you also " + strings.Join(also, " and ") + ".\nThis version of Terma CLI sends session data to your personal project only."
	if ws.otherOrgs > 0 {
		notice += "\nTo keep recording for your other organizations, use the latest Terma CLI 0.3 release."
	}
	return notice
}

func fetchWorkspace(ctx context.Context, client *api.Client) (workspace, error) {
	orgs, err := fetchOrganizations(ctx, client)
	if err != nil {
		return workspace{}, fmt.Errorf("list your organizations: %w", err)
	}
	org, err := personalOrganization(orgs)
	if err != nil {
		return workspace{}, err
	}
	projects, err := fetchProjects(ctx, client, org.ID)
	if err != nil {
		return workspace{}, fmt.Errorf("list your projects: %w", err)
	}
	p, err := defaultProject(projects)
	if err != nil {
		return workspace{}, err
	}
	return workspace{org: org, project: p, otherOrgs: len(orgs) - 1, otherProjects: len(projects) - 1}, nil
}

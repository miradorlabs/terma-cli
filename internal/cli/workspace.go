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

const desktopRefusal = "this account is not compatible with this version of Terma CLI: "

type incompatibleError struct{ msg string }

func (e *incompatibleError) forDesktop() string {
	return desktopRefusal + strings.TrimPrefix(e.msg, desktopRefusal)
}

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
	errNoPersonalWorkspace = &incompatibleError{"your account has no user profile yet: sign in to Terma on the web to create it, then run `terma setup` again."}
	errNoDefaultProject    = &incompatibleError{"your user profile is not ready yet: sign in to Terma on the web to finish creating it, then run `terma setup` again."}
	errManyPersonal        = &incompatibleError{desktopRefusal + "it has more than one user profile, which should not happen. Contact Terma support."}
	errManyDefaultProjects = &incompatibleError{desktopRefusal + "its user profile is set up more than once, which should not happen. Contact Terma support."}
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
	if ws.otherOrgs == 0 && ws.otherProjects == 0 {
		return ""
	}
	return "this version of Terma CLI sends session data to your user profile only."
}

func withoutOrgWording(err error) error {
	refused, ok := errors.AsType[*api.Error](err)
	if !ok || !refused.OrgNotAccessible() {
		return err
	}
	reworded := *refused
	reworded.Message = "you do not have access"
	return &reworded
}

func fetchWorkspace(ctx context.Context, client *api.Client) (workspace, error) {
	orgs, err := fetchOrganizations(ctx, client)
	if err != nil {
		return workspace{}, fmt.Errorf("look up your account: %w", err)
	}
	org, err := personalOrganization(orgs)
	if err != nil {
		return workspace{}, err
	}
	projects, err := fetchProjects(ctx, client, org.ID)
	if err != nil {
		return workspace{}, fmt.Errorf("look up your user profile: %w", withoutOrgWording(err))
	}
	p, err := defaultProject(projects)
	if err != nil {
		return workspace{}, err
	}
	return workspace{org: org, project: p, otherOrgs: len(orgs) - 1, otherProjects: len(projects) - 1}, nil
}

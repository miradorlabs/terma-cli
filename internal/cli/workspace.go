package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/api"
)

type workspace struct {
	org     organization
	project project
}

const (
	soloOnly       = "This version of Terma CLI supports only a single personal workspace: one personal organization with its one default project."
	sharedUseOlder = "Accounts in shared organizations should use Terma CLI 0.3.x."
	nothingSetUp   = "Nothing was set up."
	olderLeftAsIs  = "The previous terma's setup on this machine was left as it was, but this version does not record with it until `terma setup` succeeds."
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
	errNoPersonalWorkspace = &incompatibleError{"this account has no personal workspace yet: sign in to Terma on the web to create it, then run `terma setup` again. " +
		soloOnly + " " + sharedUseOlder}
	errNoDefaultProject = &incompatibleError{"your personal workspace has no default project yet: sign in to Terma on the web to finish creating it, then run `terma setup` again."}
)

func incompatible(what string) error {
	return &incompatibleError{fmt.Sprintf("this account is not compatible with this version of Terma CLI: %s. %s %s", what, soloOnly, sharedUseOlder)}
}

func personalOrganization(orgs []organization) (organization, error) {
	personal := 0
	for _, o := range orgs {
		if strings.EqualFold(o.Type, "personal") {
			personal++
		}
	}
	switch {
	case personal == 0:
		return organization{}, errNoPersonalWorkspace
	case len(orgs) > 1:
		return organization{}, incompatible(fmt.Sprintf("it belongs to %d organizations", len(orgs)))
	}
	return orgs[0], nil
}

func defaultProject(projects []project) (project, error) {
	switch {
	case len(projects) > 1:
		return project{}, incompatible(fmt.Sprintf("its personal workspace has %d projects", len(projects)))
	case len(projects) == 0 || !projects[0].IsDefault:
		return project{}, errNoDefaultProject
	}
	return projects[0], nil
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
	return workspace{org: org, project: p}, nil
}

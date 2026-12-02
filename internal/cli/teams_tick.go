package cli

import (
	"cmp"
	"context"
	"fmt"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type tick struct {
	team                 routing.Team
	teamName, enrollment string
	notes                []string
}

func prepareTick(ctx context.Context, client *api.Client, authURL, orgID string, t teamRow) (*tick, error) {
	pol, err := fetchTeamPolicy(ctx, client, authURL, orgID, t.ID)
	switch {
	case teamNotFound(err):
		return nil, fmt.Errorf("project %s is no longer one of your projects", cmp.Or(t.Name, t.ID))
	case orgNotAccessibleErr(err):
		return nil, fmt.Errorf("%s, so %s cannot be ticked", orgInaccessibleNote, cmp.Or(t.Name, t.ID))
	case err != nil:
		return nil, fmt.Errorf("fetch %s's policy: %w", cmp.Or(t.Name, t.ID), err)
	}
	if t.Default != pol.Default {
		return nil, routing.ErrDefaultContradiction
	}
	personal := pol.Default
	tk := &tick{teamName: cmp.Or(t.Name, t.ID)}
	if pol.Global() && !personal {
		pol.Mode, pol.Repositories = config.ModeRepo, nil
	}
	if !pol.Global() && len(pol.Repositories) == 0 {
		tk.notes = append(tk.notes, tk.teamName+" collects nothing until repositories are chosen for it")
	}
	tk.team = routing.Team{OrganizationID: orgID, AuthURL: authURL, TeamID: t.ID, Personal: personal, Policy: pol}
	return tk, nil
}

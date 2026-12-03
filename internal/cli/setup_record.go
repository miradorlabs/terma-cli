package cli

import (
	"errors"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func committedPrimary(st routing.State, fallback routing.Project) routing.Project {
	for _, t := range st.Projects {
		if t.ProjectID == fallback.ProjectID {
			return t
		}
	}
	return fallback
}

func (app *App) persistCommittedPolicies(st routing.State) error {
	for _, t := range st.Projects {
		if t.Policy.FetchedAt.IsZero() {
			continue
		}
		if err := routing.StoreProjectPolicy(app.stateDir, t); err != nil {
			return err
		}
	}
	return nil
}

func (app *App) recordSetupProject(cfg *config.Config, account, orgID, orgName, projectID, projectName string) error {
	var rejected error
	err := config.UpdateProfile(app.dir, cfg.ProfileName, func(p *config.Profile) {
		if account != sendas.NoPersonLane && p.Account != account {
			rejected = errors.New("signed in as someone else while setting up projects")
			return
		}
		if orgID != "" {
			if p.OrganizationID != orgID {
				p.OrganizationName = ""
			}
			p.OrganizationID = orgID
			if orgName != "" {
				p.OrganizationName = orgName
			}
		}
		if p.Project != projectID {
			p.ProjectName = ""
		}
		p.Project = projectID
		if projectName != "" && projectName != projectID {
			p.ProjectName = projectName
		}
	})
	if err != nil {
		return err
	}
	return rejected
}

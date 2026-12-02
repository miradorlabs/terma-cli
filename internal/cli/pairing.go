package cli

import (
	"errors"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func pairedLane(lane, account string) string {
	if auth.ValidAccountKey(lane) && lane != account {
		return sendas.AccountUnreadable
	}
	return lane
}

func (app *App) pairProfile(cfg *config.Config, account string) error {
	moved := false
	err := config.UpdateProfile(app.dir, cfg.ProfileName, func(p *config.Profile) {
		if moved = auth.Account(app.dir, cfg.ProfileName, cfg.AuthURL) != account; !moved {
			applyLogin(p, cfg, account)
		}
	})
	if err == nil && moved {
		return errSignedInSince
	}
	return err
}

var errSignedInSince = errors.New("this machine signed in as someone else while setup ran: run `terma setup` again")

func recordOrganization(dir, profile string, cred *auth.Credential, org *organization) error {
	moved := false
	err := config.UpdateProfile(dir, profile, func(p *config.Profile) {
		if moved = p.Account != cred.Account(); !moved {
			if p.OrganizationID != org.ID {
				p.Team, p.TeamName = "", ""
			}
			p.OrganizationID, p.OrganizationName = org.ID, org.Name
		}
	})
	if err == nil && moved {
		return errSignedInSince
	}
	return err
}

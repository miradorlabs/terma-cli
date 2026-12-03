package cli

import (
	"errors"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type defaultObservation struct {
	teamID string
	listed *bool
	policy config.Policy
}

func (app *App) observeDefaults(profile, account string, obs []defaultObservation) error {
	var contradiction error
	observe := func(s *routing.State) error {
		contradiction = nil
		for _, o := range obs {
			contradiction = errors.Join(contradiction, s.ObserveDefault(o.teamID, o.listed, o.policy.Default, o.policy.DefaultKnown))
		}
		return nil
	}
	_, err := routing.Update(app.stateDir, profile, routing.Expect{Account: account}, observe)
	switch {
	case errors.Is(err, routing.ErrNoState), errors.Is(err, routing.ErrAccountMismatch):
		_ = observe(&routing.State{Account: account})
	case err != nil:
		return err
	}
	return contradiction
}

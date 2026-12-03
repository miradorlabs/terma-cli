package cli

import (
	"errors"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type defaultObservation struct {
	teamID string
	listed bool
	policy config.Policy
}

func listConflicts(obs []defaultObservation) error {
	var err error
	for _, o := range obs {
		err = errors.Join(err, routing.ListConflict(o.teamID, o.listed, o.policy))
	}
	return err
}

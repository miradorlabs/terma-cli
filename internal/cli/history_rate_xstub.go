package cli

import (
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
)

func resolveHistoryRates(_ string, _ config.Config, background bool) (history.Rates, error) {
	return history.DefaultRates(background), nil
}

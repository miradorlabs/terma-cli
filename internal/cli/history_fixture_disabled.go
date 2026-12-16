//go:build !historyupload_qa

package cli

import (
	"context"
	"errors"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func (*App) reviewOptions(*history.Options, historyUploadArgs, *config.Config) {}

func (*App) retryHistoryEnd(context.Context, backfillmeta.Job) {}

func (*App) checkHistoryFixture() error {
	return errors.New("history fixture unavailable in this build")
}
func (*App) EnableHistoryFixture(func() string) error {
	return errors.New("history fixture unavailable in this build")
}

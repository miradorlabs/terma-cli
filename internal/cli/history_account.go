package cli

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const historyErrAccountMismatch = "account_mismatch"

type historyUploadArgs struct {
	since        string
	activeWindow string
	dryRun       bool
	retryFailed  bool
	expectUser   string
}

type historyStreamAccount struct {
	UserID string `json:"user_id"`
	Env    string `json:"env"`
}

func expectedUserFlag(cmd *cobra.Command, value string) (string, error) {
	if !cmd.Flags().Changed("expect-user") {
		return "", nil
	}
	if value != "" && !strings.ContainsFunc(value, unicode.IsSpace) {
		return value, nil
	}
	return "", errors.New("--expect-user needs the signed-in user's id, without spaces")
}

func checkExpectedUser(lane, authURL, env, expect string) error {
	if expect == "" || lane == "" || lane == sendas.AccountUnreadable {
		return nil
	}
	if lane == auth.AccountKey(authURL, expect) {
		return nil
	}
	return &historyError{
		code: historyErrAccountMismatch,
		exit: ExitAccountMismatch,
		err:  fmt.Errorf("this terma profile is not signed in as user %s on %s; sign in as that user with `terma login` and run the upload again", expect, env),
	}
}

func streamAccount(cfg *config.Config, lane string) historyStreamAccount {
	acct := historyStreamAccount{Env: cfg.Environment}
	if cfg.ServerKeySignIn || !auth.ValidAccountKey(lane) {
		return acct
	}
	ident, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName)
	if err == nil && ident.Account() == lane && ident.CheckEnvironment(cfg.AuthURL) == nil {
		acct.UserID = ident.UserID
	}
	return acct
}

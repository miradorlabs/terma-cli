package cli

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const historyErrAccountMismatch = "account_mismatch"

type historyUploadArgs struct {
	since        string
	activeWindow string
	dryRun       bool
	retryFailed  bool
	expectUser   string
	harnesses    []string

	maxRate       string
	offlineWait   string
	background    bool
	supervised    bool
	expectAccount string
	jobGen        uint64
	sup           *supervisedRun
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

func supervisedExpectUser(value string) (string, error) {
	if strings.ContainsFunc(value, unicode.IsSpace) {
		return "", errors.New("the queued background upload has an invalid expected user id")
	}
	return value, nil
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

type pinnedSignIn struct {
	cfg    *config.Config
	cred   *auth.Credential
	expect string
}

func pinHistoryCredential(cfg *config.Config, lane, expect string) (*pinnedSignIn, error) {
	cred, err := auth.LoadCredential(cfg.Dir, cfg.ProfileName)
	if errors.Is(err, auth.ErrNotLoggedIn) {
		return nil, &historyError{code: historyErrSignedOut, exit: ExitSignedOut, err: err}
	}
	if err != nil {
		return nil, err
	}
	if cred.Account() != lane {
		return nil, accountChanged(expect)
	}
	return &pinnedSignIn{cfg: cfg, cred: cred, expect: expect}, nil
}

func (p *pinnedSignIn) credential() (*auth.Credential, error) {
	if ident, err := auth.LoadIdentity(p.cfg.Dir, p.cfg.ProfileName); err == nil && ident.SessionID == p.cred.SessionID {
		held := *p.cred
		return &held, nil
	}
	cred, err := auth.LoadCredential(p.cfg.Dir, p.cfg.ProfileName)
	if err != nil {
		return nil, err
	}
	if cred.Account() != p.cred.Account() {
		if p.expect == "" {
			return nil, accountChanged("")
		}
		return nil, &history.AccountChangedError{Err: accountChanged(p.expect)}
	}
	return cred, nil
}

func accountChanged(expect string) error {
	err := errors.New("this terma profile signed in as another account after the upload started")
	if expect == "" {
		return err
	}
	return &historyError{
		code: historyErrAccountMismatch,
		exit: ExitAccountMismatch,
		err:  fmt.Errorf("%w; nothing more is sent: expected user %s", err, expect),
	}
}

func historySetupLost(err error) error {
	return &historyError{code: historyErrNotSetUp, exit: ExitNotSetUp, err: fmt.Errorf("%w: %w", history.ErrSetupLost, err)}
}

func (app *App) reloadHistoryState(profile, lane string, laneGen uint64, failOnSignInLost bool, expectUser string) (routing.State, error) {
	if !app.stateReady() {
		return routing.State{}, historySetupLost(errTornDown)
	}
	freshCfg, err := app.loadConfig()
	if err != nil {
		return routing.State{}, err
	}
	if freshCfg.ProfileName != profile {
		return routing.State{}, errors.New("active profile changed during upload")
	}
	freshLane := app.profileLane(freshCfg)
	if expectUser != "" && !freshCfg.ServerKeySignIn {
		if signedIn, _ := auth.AccountAt(freshCfg.Dir, freshCfg.ProfileName); auth.ValidAccountKey(signedIn) && signedIn != lane {
			return routing.State{}, &history.AccountChangedError{Err: accountChanged(expectUser)}
		}
	}
	if freshLane != lane {
		if failOnSignInLost && freshLane == "" {
			return routing.State{}, fmt.Errorf("%w: signed out during upload", auth.ErrNotLoggedIn)
		}
		return routing.State{}, errors.New("active sign-in account changed during upload")
	}
	if failOnSignInLost && !freshCfg.ServerKeySignIn && auth.Retired(freshCfg.Dir, freshCfg.ProfileName) {
		return routing.State{}, auth.ErrSignInRetired
	}
	if _, gen := app.signInSource(freshCfg).Lane(); gen != laneGen {
		return routing.State{}, errors.New("active sign-in changed during upload")
	}
	fresh, found, loadErr := routing.Load(app.stateDir, freshCfg.ProfileName)
	if reason, detail := routingStateProblem(fresh, found, loadErr, lane); reason != "" {
		if failOnSignInLost && reason == "signed_out" {
			return routing.State{}, fmt.Errorf("%w: %s", auth.ErrNotLoggedIn, detail)
		}
		return routing.State{}, errors.New(detail)
	}
	return fresh, nil
}

func (s *signInSource) historyToken(fallback string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sent) > 0 {
		return s.sent[len(s.sent)-1].token
	}
	return fallback
}

package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

type orgRef struct {
	ID   string
	Name string
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func parseOrgRef(arg string) orgRef {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return orgRef{}
	}
	if uuidPattern.MatchString(arg) {
		return orgRef{ID: arg}
	}
	return orgRef{Name: arg}
}

func (r orgRef) empty() bool { return r.ID == "" && r.Name == "" }

func (r orgRef) String() string { return cmp.Or(r.Name, r.ID) }

func (r orgRef) names(o organization) bool {
	if r.ID != "" {
		return r.ID == o.ID
	}
	return strings.EqualFold(r.Name, o.Name)
}

type signInOptions struct {
	noBrowser          bool
	deviceAuth         bool
	pauseBeforeBrowser bool
	org                orgRef
	storage            *setupStorage
}

type setupStorage struct {
	insecure    bool
	changed     bool
	keychainOut io.Writer
}

func (s *setupStorage) wantsFile(dir string) bool {
	if s == nil {
		return config.InsecureStorage(dir)
	}
	return s.insecure
}

func (s *setupStorage) hint() io.Writer {
	if s == nil || s.insecure {
		return nil
	}
	return s.keychainOut
}

func (s *setupStorage) apply(dir string) error {
	if s == nil || s.insecure == config.InsecureStorage(dir) {
		return nil
	}
	err := config.UpdateFile(dir, func(file *config.File) { file.InsecureStorage = s.insecure })
	s.changed = err == nil
	return err
}

func (app *App) signIn(cmd *cobra.Command, cfg *config.Config, opts signInOptions) (*auth.Credential, workspace, error) {
	if cfg.APIKey != "" {
		return nil, workspace{}, errors.New("TERMA_API_KEY is set — unset it to sign in as a user, or keep using the server key")
	}
	ctx := cmd.Context()
	var ws workspace
	compatible := func(verified *auth.Credential, _ identityResponse) (bool, error) {
		var err error
		_, ws, err = app.checkWorkspace(ctx, cfg, verified)
		if err == nil {
			err = matchSetupWorkspace(ws, opts.org, cfg.ProjectID)
		}
		return err == nil, err
	}
	if cred, ok, err := app.reuseStoredSession(ctx, cfg, compatible, opts.storage); err != nil {
		return nil, workspace{}, err
	} else if ok {
		return cred, ws, nil
	}

	if opts.pauseBeforeBrowser && !opts.noBrowser && !opts.deviceAuth && canPrompt() {
		if err := waitForBrowserEnter(cmd); err != nil {
			return nil, workspace{}, err
		}
	}
	installation, err := config.PendingInstallationID(app.dir)
	if err != nil {
		return nil, workspace{}, err
	}
	client := api.NewSignIn(cfg.AuthURL, app.version, installation)
	login := auth.LoginOptions{
		AppURL:    cfg.AppURL,
		Label:     auth.DefaultLabel(),
		NoBrowser: opts.noBrowser,
		Out:       cmd.ErrOrStderr(),
	}
	if opts.deviceAuth {
		login.CodeIn = cmd.InOrStdin()
	}
	cred, err := auth.Login(ctx, client, login)
	if err != nil {
		return nil, workspace{}, err
	}
	if cred, ws, err = app.checkWorkspace(ctx, cfg, cred); err != nil {
		if _, refused := errors.AsType[*incompatibleError](err); refused {
			_ = app.revokeSession(ctx, cfg, cred)
		}
		return nil, workspace{}, err
	}
	if err := matchSetupWorkspace(ws, opts.org, cfg.ProjectID); err != nil {
		_ = app.revokeSession(ctx, cfg, cred)
		return nil, workspace{}, err
	}
	if err := config.KeepInstallationID(app.dir, installation); err != nil {
		_ = app.revokeSession(ctx, cfg, cred)
		return nil, workspace{}, err
	}
	if err := app.storeLogin(ctx, cfg, cred, opts.storage, cmd.ErrOrStderr()); err != nil {
		return nil, workspace{}, err
	}
	return cred, ws, nil
}

func (app *App) checkWorkspace(ctx context.Context, cfg *config.Config, cred *auth.Credential) (*auth.Credential, workspace, error) {
	unstored := *cfg
	unstored.ProfileName = ""
	client, err := api.New(&unstored, api.Options{Version: app.version, Credential: cred})
	if err != nil {
		return cred, workspace{}, err
	}
	ws, err := fetchWorkspace(ctx, client)
	return client.Credential(), ws, app.nothingWasSetUp(err)
}

func (app *App) storeLogin(ctx context.Context, cfg *config.Config, cred *auth.Credential, storage *setupStorage, warnings io.Writer) error {
	if err := storage.apply(app.dir); err != nil {
		_ = app.revokeSession(ctx, cfg, cred)
		return err
	}
	var replaced *auth.Credential
	err := app.withKeychainHint(storage.hint(), func() error {
		var err error
		replaced, err = auth.SaveCredential(app.dir, cfg.ProfileName, cred)
		return err
	})
	if err != nil {
		_ = app.revokeSession(ctx, cfg, cred)
		return err
	}
	err = app.pairProfile(cfg, cred.Account())
	if replaced != nil {
		if revokeErr := app.revokeSession(ctx, cfg, replaced); revokeErr != nil {
			fmt.Fprintln(warnings, "Warning: the previous session may still be active. Sign it out from the Terma web app.")
		}
	}
	if err != nil {
		return err
	}
	app.retireOlderSignIns(ctx, cfg.AuthURL)
	_ = coach.WipeServer(app.stateDir, cred.Account())
	app.syncCoachGuide(ctx)
	return nil
}

func (app *App) retireOlderSignIns(ctx context.Context, authURL string) {
	app.retireLegacySessions(ctx, authURL)
	_ = keystore.RetainOnly(app.dir, serverKeyProjects(app.dir))
}

func (app *App) retireLegacySessions(ctx context.Context, authURL string) {
	if signIns, err := auth.LegacySignIns(app.dir, true); err == nil {
		revokeCtx, cancel := context.WithTimeout(ctx, legacyRevokeWait)
		var wg sync.WaitGroup
		for _, s := range signIns {
			if s.AccessToken != "" && sameHost(s.AuthURL, authURL) {
				wg.Go(func() { _ = api.RevokeLegacySession(revokeCtx, s.AuthURL, app.version, s.AccessToken) })
			}
		}
		wg.Wait()
		cancel()
	}
	_ = auth.ForgetLegacy(app.dir)
}

const legacyRevokeWait = 5 * time.Second

func serverKeyProjects(dir string) []string {
	file, err := config.LoadFile(dir)
	if err != nil {
		return nil
	}
	var projects []string
	for _, p := range file.Profiles {
		if p != nil && p.ServerKeySignIn && p.Project != "" {
			projects = append(projects, p.Project)
		}
	}
	return projects
}

type sessionCheck func(verified *auth.Credential, whoami identityResponse) (bool, error)

var errKeychainLocked = errors.New("the system keychain holding your sign-in is locked or unavailable: unlock it (on macOS over SSH, `security unlock-keychain`) and run `terma setup` again, or pass --insecure-storage to keep credentials in a file")

func (app *App) reuseStoredSession(ctx context.Context, cfg *config.Config, accept sessionCheck, storage *setupStorage) (*auth.Credential, bool, error) {
	var cred *auth.Credential
	err := app.withKeychainHint(storage.hint(), func() error {
		var err error
		cred, err = auth.LoadCredential(app.dir, cfg.ProfileName)
		return err
	})
	if secret.IsUnavailable(err) && !storage.wantsFile(app.dir) {
		return nil, false, errKeychainLocked
	}
	if err != nil || cred.CheckEnvironment(cfg.AuthURL) != nil || cred.RefreshToken == "" {
		return nil, false, nil
	}
	verified, identity, err := app.verifyCredential(ctx, cfg, cred)
	if errors.Is(err, auth.ErrNotLoggedIn) {
		_ = auth.DeleteCredentialIf(app.dir, cfg.ProfileName, cred.RefreshToken)
		return nil, false, nil
	}
	if errors.Is(err, api.ErrSignInUnavailable) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if accept != nil {
		if ok, err := accept(verified, identity); err != nil || !ok {
			return nil, false, err
		}
	}
	if err := storage.apply(app.dir); err != nil {
		return nil, false, err
	}
	var stored *auth.Credential
	err = app.withKeychainHint(storage.hint(), func() error {
		if err := auth.Relocate(app.dir); err != nil {
			return err
		}
		var err error
		stored, err = auth.LoadCredential(app.dir, cfg.ProfileName)
		return err
	})
	switch {
	case err != nil:
		return nil, false, err
	case stored.SessionID != verified.SessionID:
		return nil, false, errors.New("this machine signed in again while setup ran: run `terma setup` again")
	default:
		verified = stored
	}
	verified.UserEmail = cmp.Or(identity.Email, verified.UserEmail)
	if err := app.pairProfile(cfg, verified.Account()); err != nil {
		return nil, false, err
	}
	if auth.HasLegacySignIns(app.dir) {
		app.retireOlderSignIns(ctx, cfg.AuthURL)
	}
	return verified, true, nil
}

func (app *App) verifyCredential(ctx context.Context, cfg *config.Config, cred *auth.Credential) (*auth.Credential, identityResponse, error) {
	client, err := api.New(cfg, api.Options{Version: app.version, Credential: cred})
	if err != nil {
		return nil, identityResponse{}, err
	}
	var identity identityResponse
	if err := client.AuthGet(ctx, "/v1/whoami", nil, &identity); err != nil {
		return nil, identityResponse{}, err
	}
	return client.Credential(), identity, nil
}

func fetchOrganizations(ctx context.Context, client *api.Client) ([]organization, error) {
	var resp listOrganizationsResponse
	if err := client.AuthGet(ctx, "/v1/organizations", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Organizations, nil
}

func (app *App) revokeSession(ctx context.Context, cfg *config.Config, cred *auth.Credential) error {
	if cred.RefreshToken == "" {
		return nil
	}
	if err := cred.CheckEnvironment(cfg.AuthURL); err != nil {
		return fmt.Errorf("the session was not revoked, and is left to expire: %w", err)
	}
	if !cred.RefreshInDoubtSince.IsZero() {
		_, err := api.RevokeInterruptedToken(ctx, cfg.AuthURL, app.version, cred.RefreshToken)
		if err != nil {
			return fmt.Errorf("the interrupted session is left to expire: %w", err)
		}
		return nil
	}
	_, err := api.RevokeRefreshToken(ctx, cfg.AuthURL, app.version, cred.RefreshToken)
	return err
}

func applyLogin(p *config.Profile, cfg *config.Config, account string) {
	if p.Account != account || p.ServerKeySignIn {
		p.OrganizationID, p.OrganizationName, p.Project, p.ProjectName = "", "", "", ""
	}
	p.Account = account
	p.PinEnvironment(cfg.Environment)
	p.SetServerKeySignIn(false, "")
}

func waitForBrowserEnter(cmd *cobra.Command) error {
	fmt.Fprint(cmd.ErrOrStderr(), "Press Enter to open your browser and sign in to Terma (Ctrl-C to cancel): ")
	var key [1]byte
	for {
		n, err := cmd.InOrStdin().Read(key[:])
		if n > 0 && key[0] == '\n' {
			return cmd.Context().Err()
		}
		if err != nil {
			return fmt.Errorf("read browser confirmation: %w", err)
		}
	}
}

type identityResponse struct {
	OrganizationID string          `json:"organization_id"`
	ProjectID      string          `json:"project_id"`
	AuthType       string          `json:"auth_type"`
	UserID         string          `json:"user_id"`
	Email          string          `json:"email"`
	Permissions    *keyPermissions `json:"permissions,omitempty"`
}

type keyPermissions struct {
	Read   bool `json:"read"`
	Write  bool `json:"write"`
	Ingest bool `json:"ingest"`
}

func reportCredentialStore(ui *setupUI, cfg *config.Config, insecure bool) {
	file := output.TildePath(config.CredentialsPath(cfg.Dir))
	switch {
	case !auth.StoredInFile(cfg.Dir, cfg.ProfileName):
		ui.Summary("Credentials", "in the system keychain")
	case insecure:
		ui.Summary("Credentials", "in plain text in "+file+" (--insecure-storage)")
	default:
		ui.Caution("Credentials", "in plain text in "+file+": no system keychain could be used")
	}
}

func (app *App) settleSecrets(ui *setupUI, cfg *config.Config, insecure bool, keychainOut io.Writer) {
	if !insecure && auth.StoredInFile(cfg.Dir, cfg.ProfileName) {
		if err := config.UpdateFile(cfg.Dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
			fmt.Fprintf(ui.Detail(), "  could not record the plain-text fallback: %v\n", err)
		}
	}
	var relocated, moved error
	_ = app.withKeychainHint(keychainOut, func() error {
		relocated, moved = auth.Relocate(cfg.Dir), keystore.Relocate(cfg.Dir)
		return nil
	})
	if relocated != nil {
		fmt.Fprintf(ui.Detail(), "  could not move the other profiles' credentials: %v\n", relocated)
	}
	if moved != nil {
		fmt.Fprintf(ui.Detail(), "  could not move the project keys: %v\n", moved)
	}
}

const keychainHint = "Waiting for the system keychain to unlock... (if no prompt appears, cancel and run `terma setup --insecure-storage`)"

func (app *App) withKeychainHint(errOut io.Writer, fn func() error) error {
	if runtime.GOOS != "linux" || errOut == nil || app.keychainHintDelay <= 0 || config.InsecureStorage(app.dir) {
		return fn()
	}
	done := make(chan struct{})
	timer := time.NewTimer(app.keychainHintDelay)
	var wg sync.WaitGroup
	wg.Go(func() {
		select {
		case <-timer.C:
			fmt.Fprintln(errOut, keychainHint)
		case <-done:
		}
	})
	err := fn()
	timer.Stop()
	close(done)
	wg.Wait()
	return err
}

func signedInAs(cfg *config.Config, org organization) string {
	who := "signed in"
	if cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName); err == nil && cred.UserEmail != "" {
		who = cred.UserEmail
	}
	return who + " (" + cmp.Or(org.Name, org.ID) + ")"
}

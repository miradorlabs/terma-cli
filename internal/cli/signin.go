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

type signInOptions struct {
	org                orgRef
	noBrowser          bool
	pauseBeforeBrowser bool
	keychainOut        io.Writer
}

func (app *App) signIn(cmd *cobra.Command, cfg *config.Config, opts signInOptions) (*auth.Credential, error) {
	if cfg.APIKey != "" {
		return nil, errors.New("TERMA_API_KEY is set — unset it to sign in as a user, or keep using the server key")
	}
	ctx := cmd.Context()
	if cred, ok, err := app.reuseStoredSession(ctx, cfg, nil, opts.keychainOut); err != nil {
		return nil, err
	} else if ok {
		return cred, nil
	}

	if opts.pauseBeforeBrowser && !opts.noBrowser && canPrompt() {
		if err := waitForBrowserEnter(cmd); err != nil {
			return nil, err
		}
	}
	installation, err := config.InstallationID(app.dir)
	if err != nil {
		return nil, err
	}
	client := api.NewSignIn(cfg.AuthURL, app.version, installation)
	cred, err := auth.Login(ctx, client, auth.LoginOptions{
		AppURL:    cfg.AppURL,
		Label:     auth.DefaultLabel(),
		NoBrowser: opts.noBrowser,
		Out:       cmd.ErrOrStderr(),
	})
	if err != nil {
		return nil, err
	}
	if err := app.storeLogin(ctx, cfg, cred, opts.keychainOut); err != nil {
		return nil, err
	}
	return cred, nil
}

func (app *App) storeLogin(ctx context.Context, cfg *config.Config, cred *auth.Credential, keychainOut io.Writer) error {
	var replaced *auth.Credential
	err := app.withKeychainHint(keychainOut, func() error {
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
		_ = app.revokeSession(ctx, cfg, replaced)
	}
	if err != nil {
		return err
	}
	app.retireOlderSignIns(ctx, cfg.AuthURL)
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

func (app *App) reuseStoredSession(ctx context.Context, cfg *config.Config, accept sessionCheck, keychainOut io.Writer) (*auth.Credential, bool, error) {
	var cred *auth.Credential
	err := app.withKeychainHint(keychainOut, func() error {
		var err error
		cred, err = auth.LoadCredential(app.dir, cfg.ProfileName)
		return err
	})
	if secret.IsUnavailable(err) && !config.InsecureStorage(app.dir) {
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
	if err != nil {
		return nil, false, err
	}
	if accept != nil {
		if ok, err := accept(verified, identity); err != nil || !ok {
			return nil, false, err
		}
	}
	var stored *auth.Credential
	err = app.withKeychainHint(keychainOut, func() error {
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

var errNoOrganization = errors.New("you belong to no Terma organization yet: create or join one in the Terma app, then run `terma setup` again")

var errNotYourOrganization = errors.New("not one of your organizations")

func fetchOrganizations(ctx context.Context, client *api.Client) ([]organization, error) {
	var resp listOrganizationsResponse
	if err := client.AuthGet(ctx, "/v1/organizations", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Organizations, nil
}

func matchOrganization(orgs []organization, query string) (*organization, error) {
	return organizationKind.match(orgs, query)
}

var errRefreshInDoubt = errors.New("a refresh of this session got no answer, so its refresh token may be spent; it is left to expire")

func (app *App) revokeSession(ctx context.Context, cfg *config.Config, cred *auth.Credential) error {
	if cred.RefreshToken == "" {
		return nil
	}
	if !cred.RefreshInDoubtSince.IsZero() {
		return errRefreshInDoubt
	}
	if err := cred.CheckEnvironment(cfg.AuthURL); err != nil {
		return fmt.Errorf("the session was not revoked, and is left to expire: %w", err)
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

func signedInAs(cfg *config.Config) string {
	who := "signed in"
	if cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName); err == nil && cred.UserEmail != "" {
		who = cred.UserEmail
	}
	if org := cmp.Or(cfg.OrganizationName, cfg.OrganizationID); org != "" {
		who += " (" + org + ")"
	}
	return who
}

func signedInSummary(cfg *config.Config, disc *setupDiscovery) string {
	if disc == nil {
		return signedInAs(cfg)
	}
	who := "signed in"
	if cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName); err == nil && cred.UserEmail != "" {
		who = cred.UserEmail
	}
	if len(disc.orgs) == 1 {
		if org := cmp.Or(disc.orgs[0].Name, disc.orgs[0].ID); org != "" {
			who += " (" + org + ")"
		}
	}
	return who
}

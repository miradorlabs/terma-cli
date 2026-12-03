package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func (app *App) checkDesktopGrant(f setupFlags) error {
	switch {
	case !f.assumeYes:
		return errors.New("--desktop-grant needs -y")
	case parseOrgRef(f.org).ID == "":
		return errors.New("--desktop-grant needs --org with the organization's id")
	case !uuidPattern.MatchString(app.flags.projectID):
		return errors.New("--desktop-grant needs --project with the project's id")
	case f.noBrowser:
		return errors.New("--desktop-grant opens no browser: drop --no-browser")
	case f.managedConfig != "":
		return errors.New("--desktop-grant signs this machine in: drop --managed-config")
	case f.printConfig:
		return errors.New("--desktop-grant signs this machine in: drop --print-config")
	}
	return nil
}

func (app *App) signInWithGrant(cmd *cobra.Command, cfg *config.Config, orgID string) (*config.Config, *organization, error) {
	ctx := cmd.Context()
	in, out := cmd.InOrStdin(), cmd.OutOrStdout()
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprintln(cmd.ErrOrStderr(), `terma setup --desktop-grant is for Terma Desktop: it reads {"user_id","org_id"} and then {"code"} as JSON lines on stdin.`)
	}
	desktop, err := auth.ReadGrantIdentity(ctx, in, 0)
	if err != nil {
		return nil, nil, err
	}
	if desktop.OrgID != "" && !strings.EqualFold(desktop.OrgID, orgID) {
		return nil, nil, &auth.GrantError{Code: auth.GrantBadInput, Message: "org_id does not match --org"}
	}
	var chosen *organization
	sameDesktop := func(verified *auth.Credential, whoami identityResponse) (bool, error) {
		if !strings.EqualFold(cmp.Or(whoami.UserID, verified.UserID), desktop.UserID) {
			return false, nil
		}
		client, err := api.New(cfg, api.Options{Version: app.version, Credential: verified})
		if err != nil {
			return false, err
		}
		orgs, err := fetchOrganizations(ctx, client)
		chosen, err = grantOrganization(orgs, err, orgID)
		return err == nil, err
	}
	signedIn, reused, err := app.reuseStoredSession(ctx, cfg, sameDesktop, nil)
	if err != nil {
		return nil, nil, err
	}
	if !reused {
		installation, err := config.InstallationID(app.dir)
		if err != nil {
			return nil, nil, err
		}
		client := api.NewSignIn(cfg.AuthURL, app.version, installation)
		cred, err := auth.LoginWithGrant(ctx, client, auth.GrantOptions{Label: auth.DesktopLabel(), In: in, Out: out})
		if err != nil {
			return nil, nil, err
		}
		if !strings.EqualFold(cred.UserID, desktop.UserID) {
			_ = app.revokeSession(ctx, cfg, cred)
			return nil, nil, &auth.GrantError{Code: auth.GrantIdentityMismatch,
				Message: "the code signed in another user than Terma Desktop's"}
		}
		cred.Label = auth.DesktopLabel()
		if cred, chosen, err = app.checkGrantOrganization(ctx, cfg, cred, orgID); err != nil {
			if _, refused := errors.AsType[*auth.GrantError](err); refused {
				_ = app.revokeSession(ctx, cfg, cred)
			}
			return nil, nil, err
		}
		if err := app.storeLogin(ctx, cfg, cred, nil); err != nil {
			return nil, nil, err
		}
		signedIn = cred
	}
	if err := recordOrganization(app.dir, cfg.ProfileName, signedIn, chosen); err != nil {
		return nil, nil, err
	}
	if reused {
		if err := auth.WriteGrantReused(out); err != nil {
			return nil, nil, err
		}
	}
	cfg, err = app.loadConfig()
	return cfg, chosen, err
}

func (app *App) checkGrantOrganization(ctx context.Context, cfg *config.Config, cred *auth.Credential, orgID string) (*auth.Credential, *organization, error) {
	unstored := *cfg
	unstored.ProfileName = ""
	client, err := api.New(&unstored, api.Options{Version: app.version, Credential: cred})
	if err != nil {
		return cred, nil, err
	}
	orgs, err := fetchOrganizations(ctx, client)
	org, err := grantOrganization(orgs, err, orgID)
	return client.Credential(), org, err
}

func grantOrganization(orgs []organization, err error, orgID string) (*organization, error) {
	switch {
	case err != nil:
		return nil, err
	case len(orgs) == 0:
		return nil, &auth.GrantError{Code: auth.GrantBadInput, Message: "the signed-in user belongs to no Terma organization yet"}
	}
	org, err := matchOrganization(orgs, orgID)
	if errors.As(err, new(noMatchError)) {
		return nil, &auth.GrantError{Code: auth.GrantBadInput, Message: "--org is not an organization the signed-in user belongs to", Err: err}
	}
	if err == nil && org != nil && strings.EqualFold(org.Type, "personal") {
		return nil, &auth.GrantError{Code: auth.GrantBadInput, Message: "Personal cannot be enabled via --desktop-grant; run `terma setup` interactively"}
	}
	return org, err
}

func writeGrantFailure(stdout, stderr io.Writer, failure *auth.GrantError) error {
	fmt.Fprintf(stderr, "terma setup: %s: %v\n", failure.Code, failure)
	type grantFailure struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.NewEncoder(stdout).Encode(map[string]grantFailure{"error": {failure.Code, failure.Message}}); err != nil {
		return err
	}
	return exitWith(1)
}

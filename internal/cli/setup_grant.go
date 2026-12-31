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
	case f.deviceAuth:
		return errors.New("--desktop-grant reads its code from Terma Desktop: drop --device-auth")
	case f.managedConfig != "":
		return errors.New("--desktop-grant signs this machine in: drop --managed-config")
	case f.printConfig:
		return errors.New("--desktop-grant signs this machine in: drop --print-config")
	}
	return nil
}

func (app *App) signInWithGrant(cmd *cobra.Command, cfg *config.Config, orgID string, storage *setupStorage) (*config.Config, *auth.Credential, workspace, error) {
	ctx := cmd.Context()
	in, out := cmd.InOrStdin(), cmd.OutOrStdout()
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprintln(cmd.ErrOrStderr(), `terma setup --desktop-grant is for Terma Desktop: it reads {"user_id","org_id"} and then {"code"} as JSON lines on stdin.`)
	}
	desktop, err := auth.ReadGrantIdentity(ctx, in, 0)
	if err != nil {
		return nil, nil, workspace{}, err
	}
	if desktop.OrgID != "" && !strings.EqualFold(desktop.OrgID, orgID) {
		return nil, nil, workspace{}, &auth.GrantError{Code: auth.GrantBadInput, Message: "org_id does not match --org"}
	}
	var ws workspace
	sameDesktop := func(verified *auth.Credential, whoami identityResponse) (bool, error) {
		if !strings.EqualFold(cmp.Or(whoami.UserID, verified.UserID), desktop.UserID) {
			return false, nil
		}
		var err error
		_, ws, err = app.checkGrantWorkspace(ctx, cfg, verified, orgID)
		return err == nil, err
	}
	signedIn, reused, err := app.reuseStoredSession(ctx, cfg, sameDesktop, storage)
	if err != nil {
		return nil, nil, workspace{}, err
	}
	if !reused {
		installation, err := config.PendingInstallationID(app.dir)
		if err != nil {
			return nil, nil, workspace{}, err
		}
		client := api.NewSignIn(cfg.AuthURL, app.version, installation)
		cred, err := auth.LoginWithGrant(ctx, client, auth.GrantOptions{Label: auth.DesktopLabel(), In: in, Out: out})
		if err != nil {
			return nil, nil, workspace{}, err
		}
		if !strings.EqualFold(cred.UserID, desktop.UserID) {
			_ = app.revokeSession(ctx, cfg, cred)
			return nil, nil, workspace{}, &auth.GrantError{Code: auth.GrantIdentityMismatch,
				Message: "the code signed in another user than Terma Desktop's"}
		}
		cred.Label = auth.DesktopLabel()
		if cred, ws, err = app.checkGrantWorkspace(ctx, cfg, cred, orgID); err != nil {
			if _, refused := errors.AsType[*auth.GrantError](err); refused {
				_ = app.revokeSession(ctx, cfg, cred)
			}
			return nil, nil, workspace{}, err
		}
		if err := config.KeepInstallationID(app.dir, installation); err != nil {
			_ = app.revokeSession(ctx, cfg, cred)
			return nil, nil, workspace{}, err
		}
		if err := app.storeLogin(ctx, cfg, cred, storage, cmd.ErrOrStderr()); err != nil {
			return nil, nil, workspace{}, err
		}
		signedIn = cred
	}
	if reused {
		if err := auth.WriteGrantReused(out); err != nil {
			return nil, nil, workspace{}, err
		}
	}
	cfg, err = app.loadConfig()
	return cfg, signedIn, ws, err
}

func (app *App) checkGrantWorkspace(ctx context.Context, cfg *config.Config, cred *auth.Credential, orgID string) (*auth.Credential, workspace, error) {
	cred, ws, err := app.checkWorkspace(ctx, cfg, cred)
	if refusal, ok := errors.AsType[*incompatibleError](err); ok {
		return cred, ws, &auth.GrantError{Code: auth.GrantBadInput, Message: refusal.forDesktop()}
	}
	switch {
	case err != nil:
		return cred, ws, err
	case !strings.EqualFold(ws.org.ID, orgID):
		return cred, ws, &auth.GrantError{Code: auth.GrantBadInput, Message: "--org does not match the signed-in user's profile"}
	case !strings.EqualFold(ws.project.ID, app.flags.projectID):
		return cred, ws, &auth.GrantError{Code: auth.GrantBadInput, Message: "--project does not match the signed-in user's profile"}
	}
	return cred, ws, nil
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

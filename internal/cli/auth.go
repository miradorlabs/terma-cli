package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
)

func (app *App) newAuthCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "auth",
		Short:  "Credentials for programs that act as the signed-in developer",
		Hidden: true,
	}
	cmd.AddCommand(app.newAuthTokenCommand())
	return cmd
}

const signInAfterUpdate = "terma was updated and now signs in once per person: run `terma setup` to sign in again"

const (
	tokenSignedOut   = "signed_out"
	tokenNoProject   = "no_project"
	tokenRevoked     = "revoked"
	tokenUnavailable = "unavailable"
)

type tokenGrant struct {
	AccessToken    string         `json:"access_token"`
	ExpiresAt      string         `json:"expires_at"`
	OrganizationID string         `json:"organization_id"`
	ProjectID      string         `json:"project_id"`
	Projects       []tokenProject `json:"projects"`
	MCPURL         string         `json:"mcp_url"`
}

type tokenProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type tokenFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	cause   error
}

var sha256Hex = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

func (app *App) newAuthTokenCommand() *cobra.Command {
	var asJSON, forceRefresh bool
	var refusedSHA256 string
	cmd := &cobra.Command{
		Use:   "token --json",
		Short: "Print a fresh access token for the terma-mcp bridge",
		Long: `Prints one JSON object on stdout: a fresh access token with its expiry, the
ids recorded at setup and the MCP gateway's URL. Never the refresh token. On failure it exits non-zero and prints
{"error": {"code": ..., "message": ...}}, the code one of signed_out, no_project,
revoked or unavailable.

--force-refresh rotates a token that has not expired yet, once a server refused it, but
only while the stored token is still the one refused, named by its SHA-256 in
--refused-token-sha256, so the token itself never appears on a command line.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.NoArgs(cmd, args); err != nil {
				return writeTokenUsage(cmd, err)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			switch {
			case !asJSON:
				return writeTokenUsage(cmd, errors.New("only --json output is supported"))
			case forceRefresh != (refusedSHA256 != ""):
				return writeTokenUsage(cmd, errors.New("--force-refresh and --refused-token-sha256 go together"))
			case refusedSHA256 != "" && !sha256Hex.MatchString(refusedSHA256):
				return writeTokenUsage(cmd, errors.New("--refused-token-sha256 takes the token's SHA-256 as 64 hex digits"))
			}
			grant, failure := app.authToken(cmd.Context(), refusedSHA256)
			if failure != nil {
				return writeTokenFailure(cmd.OutOrStdout(), cmd.ErrOrStderr(), failure)
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(grant)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON (the only format)")
	cmd.Flags().BoolVar(&forceRefresh, "force-refresh", false, "rotate the access token although it has not expired")
	cmd.Flags().StringVar(&refusedSHA256, "refused-token-sha256", "", "with --force-refresh: hex SHA-256 of the access token a server refused")
	cmd.SetFlagErrorFunc(writeTokenUsage)
	return cmd
}

func writeTokenUsage(cmd *cobra.Command, err error) error {
	return writeTokenFailure(cmd.OutOrStdout(), cmd.ErrOrStderr(), &tokenFailure{Code: tokenUnavailable,
		Message: "this terma does not take the arguments the terma-mcp bridge passed: run `terma update`, or update the bridge", cause: err})
}

func writeTokenFailure(stdout, stderr io.Writer, failure *tokenFailure) error {
	if failure.cause != nil {
		fmt.Fprintf(stderr, "terma auth token: %s: %v\n", failure.Code, failure.cause)
	}
	if err := json.NewEncoder(stdout).Encode(map[string]*tokenFailure{"error": failure}); err != nil {
		return err
	}
	return exitWith(1)
}

func (app *App) authToken(ctx context.Context, refusedSHA256 string) (*tokenGrant, *tokenFailure) {
	cfg, err := app.loadConfig()
	if err != nil {
		return nil, &tokenFailure{Code: tokenUnavailable, Message: "terma could not read its configuration: run `terma doctor`", cause: err}
	}
	if err := cfg.CheckMCPURL(); err != nil {
		return nil, &tokenFailure{Code: tokenUnavailable, Message: "TERMA_MCP_URL is not a usable MCP gateway URL: fix it, or unset it", cause: err}
	}
	switch {
	case cfg.APIKey != "":
		return nil, &tokenFailure{Code: tokenSignedOut,
			Message: "TERMA_API_KEY is set, and a server key cannot be used for the MCP: unset it and run `terma setup` to sign in as yourself"}
	case cfg.ServerKeySignIn:
		return nil, &tokenFailure{Code: tokenSignedOut,
			Message: "terma is signed in with a project's server key, which cannot be used for the MCP: run `terma setup` to sign in as yourself"}
	}
	client, err := api.New(cfg, api.Options{Version: app.version})
	if errors.Is(err, auth.ErrNotLoggedIn) && auth.HasLegacySignIns(app.dir) {
		return nil, &tokenFailure{Code: tokenSignedOut, Message: signInAfterUpdate}
	}
	if failure := tokenFailureOf(err, false); failure != nil {
		return nil, failure
	}
	projectID := cmp.Or(cfg.ProjectID, cfg.Project)
	if projectID == "" || cfg.OrganizationID == "" {
		return nil, &tokenFailure{Code: tokenNoProject, Message: "Terma is not set up on this machine: run `terma setup`"}
	}

	if refusedSHA256 != "" {
		err = client.RefreshRefused(ctx, refusedSHA256)
	} else {
		err = client.Refresh(ctx)
	}
	if failure := tokenFailureOf(err, true); failure != nil {
		return nil, failure
	}
	listed, err := fetchProjects(ctx, client, cfg.OrganizationID)
	if apiErr, ok := errors.AsType[*api.Error](err); ok && apiErr.OrgNotAccessible() {
		return nil, &tokenFailure{Code: tokenNoProject,
			Message: "your account no longer has access to the destination saved on this machine: run `terma setup` again", cause: err}
	}
	if failure := tokenFailureOf(err, true); failure != nil {
		return nil, failure
	}
	if !slices.ContainsFunc(listed, func(p project) bool { return p.ID == projectID }) {
		message := "the destination saved on this machine is no longer available: run `terma setup` again"
		if projectID != cfg.Project {
			message = fmt.Sprintf("project %s does not match this machine's setup: leave out --project and TERMA_PROJECT_ID", projectID)
		}
		return nil, &tokenFailure{Code: tokenNoProject, Message: message}
	}
	projects := make([]tokenProject, 0, len(listed))
	for _, p := range listed {
		projects = append(projects, tokenProject{ID: p.ID, Name: p.Name})
	}
	cred := client.Credential()
	return &tokenGrant{
		AccessToken:    cred.AccessToken,
		ExpiresAt:      cred.ExpiresAt.UTC().Format(time.RFC3339),
		OrganizationID: cfg.OrganizationID,
		ProjectID:      projectID,
		Projects:       projects,
		MCPURL:         cfg.MCPURL,
	}, nil
}

func tokenFailureOf(err error, exchanged bool) *tokenFailure {
	if err == nil {
		return nil
	}
	if wrongEnv, ok := errors.AsType[*auth.ErrWrongEnvironment](err); ok {
		return &tokenFailure{Code: tokenSignedOut, Message: wrongEnv.Error()}
	}
	if errors.Is(err, auth.ErrSignInRetired) {
		return &tokenFailure{Code: tokenSignedOut, Message: auth.ErrSignInRetired.Error(), cause: err}
	}
	apiErr, isAPIErr := errors.AsType[*api.Error](err)
	if errors.Is(err, auth.ErrNotLoggedIn) || isAPIErr && apiErr.Unauthenticated() && !apiErr.WebPage {
		if exchanged {
			return &tokenFailure{Code: tokenRevoked, Message: "your Terma session has ended: run `terma setup` to sign in again", cause: err}
		}
		return &tokenFailure{Code: tokenSignedOut, Message: "not signed in to Terma: run `terma setup`"}
	}
	return &tokenFailure{Code: tokenUnavailable, Message: "Terma could not be reached to refresh the sign-in; try again shortly, or run `terma doctor`", cause: err}
}

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/spf13/cobra"
)

func (app *App) newAuthCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "auth",
		Short:  "Credentials for programs that act as the signed-in developer (disabled in 0.3.x)",
		Hidden: true,
	}
	cmd.AddCommand(app.newAuthTokenCommand())
	return cmd
}

const tokenUnavailable = "unavailable"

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
		Short: "Print a fresh access token (disabled in 0.3.x)",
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
			return writeTokenFailure(cmd.OutOrStdout(), cmd.ErrOrStderr(), &tokenFailure{
				Code:    tokenUnavailable,
				Message: app.sunsetMessage(),
			})
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON (the only format)")
	cmd.Flags().BoolVar(&forceRefresh, "force-refresh", false, "rotate the access token although it has not expired")
	cmd.Flags().StringVar(&refusedSHA256, "refused-token-sha256", "", "with --force-refresh: hex SHA-256 of the access token a server refused")
	cmd.SetFlagErrorFunc(writeTokenUsage)
	return cmd
}

func writeTokenUsage(cmd *cobra.Command, err error) error {
	return writeTokenFailure(cmd.OutOrStdout(), cmd.ErrOrStderr(), &tokenFailure{
		Code:    tokenUnavailable,
		Message: "this terma does not take the arguments the terma-mcp bridge passed: run `terma update`, or update the bridge",
		cause:   err,
	})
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

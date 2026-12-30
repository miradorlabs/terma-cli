package cli

import (
	"encoding/json"
	"fmt"
	"io"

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

func (app *App) newAuthTokenCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token --json",
		Short: "Print a fresh access token (disabled in 0.3.x)",
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.NoArgs(cmd, args); err != nil {
				return app.writeTokenUsage(cmd, err)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return writeTokenFailure(cmd.OutOrStdout(), cmd.ErrOrStderr(), &tokenFailure{
				Code:    tokenUnavailable,
				Message: app.sunsetMessage(),
			})
		},
	}
	cmd.Flags().Bool("json", false, "print JSON (the only format)")
	cmd.Flags().Bool("force-refresh", false, "rotate the access token although it has not expired")
	cmd.Flags().String("refused-token-sha256", "", "with --force-refresh: hex SHA-256 of the access token a server refused")
	cmd.SetFlagErrorFunc(app.writeTokenUsage)
	return cmd
}

func (app *App) writeTokenUsage(cmd *cobra.Command, err error) error {
	return writeTokenFailure(cmd.OutOrStdout(), cmd.ErrOrStderr(), &tokenFailure{
		Code:    tokenUnavailable,
		Message: app.sunsetMessage(),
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

package cli

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func (app *App) newRelayAuthHeaderCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth-header",
		Short: "Print the local relay's Authorization header as JSON, or {} when the relay has no token",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return writeAuthHeader(cmd.OutOrStdout(), app.stateDir)
		},
	}
	cmd.Flags().Bool("json", false, "print JSON (the only format)")
	return cmd
}

func writeAuthHeader(out io.Writer, stateDir string) error {
	if stateDir == "" {
		return exitWith(1)
	}
	headers := map[string]string{}
	if !config.StateReady(stateDir) {
		return json.NewEncoder(out).Encode(headers)
	}
	data, err := os.ReadFile(claim.TokenPath(stateDir))
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return exitWith(1)
	default:
		if token := strings.TrimSpace(string(data)); validRelayToken(token) {
			headers["Authorization"] = "Bearer " + token
		}
	}
	_ = json.NewEncoder(out).Encode(headers)
	return nil
}

func validRelayToken(token string) bool {
	return token != "" && !strings.ContainsFunc(token, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '/'
	})
}

func authHeaderCommand(args []string) bool {
	return slices.Equal(args, []string{"relay", "auth-header"}) || slices.Equal(args, []string{"relay", "auth-header", "--json"})
}

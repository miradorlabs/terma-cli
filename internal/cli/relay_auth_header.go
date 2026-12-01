package cli

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

func (app *App) newRelayAuthHeaderCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth-header",
		Short: "Print the local relay's Authorization header as JSON, or {} when the relay has no token",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			writeAuthHeader(cmd.OutOrStdout(), app.stateDir)
			return nil
		},
	}
	cmd.Flags().Bool("json", false, "print JSON (the only format)")
	return cmd
}

func writeAuthHeader(out io.Writer, stateDir string) {
	headers := map[string]string{}
	if stateDir != "" {
		if token, err := daemon.Token(stateDir); err == nil && validRelayToken(token) {
			headers["Authorization"] = "Bearer " + token
		}
	}
	_ = json.NewEncoder(out).Encode(headers)
}

func validRelayToken(token string) bool {
	return token != "" && !strings.ContainsFunc(token, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || r == '/'
	})
}

func authHeaderCommand(args []string) bool {
	return slices.Equal(args, []string{"relay", "auth-header"}) || slices.Equal(args, []string{"relay", "auth-header", "--json"})
}

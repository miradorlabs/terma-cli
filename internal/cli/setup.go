package cli

import (
	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func (app *App) newSetupCommand() *cobra.Command {
	var harnesses, org, relayService, relayAddr, managedConfig, managedTerma string
	var noBrowser, assumeYes, verbose, insecureStorage, desktopGrant bool
	cmd := &cobra.Command{
		Use:     "setup",
		Aliases: []string{"login"},
		Short:   "Disabled in 0.3.x; upgrade to the latest terma CLI for personal orgs",
		Args:    cobra.NoArgs,
		RunE:    func(*cobra.Command, []string) error { return app.sunsetError() },
	}
	cmd.Flags().StringVar(&harnesses, "harness", "", "comma-separated agents to record")
	cmd.Flags().StringVar(&org, "org", "", "organization to sign into")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the sign-in URL instead of opening a browser")
	cmd.Flags().BoolVarP(&assumeYes, "yes", "y", false, "skip prompts")
	cmd.Flags().StringVar(&relayService, "relay-service", "", "run the local relay as a background service: on or off")
	cmd.Flags().StringVar(&relayAddr, "relay-addr", "", "move the local relay to this loopback address (default "+claim.DefaultAddr+")")
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "show each step and what it wrote")
	cmd.Flags().BoolVar(&insecureStorage, "insecure-storage", false, "save credentials in plain text instead of the system keychain")
	cmd.Flags().StringVar(&managedConfig, "managed-config", "", "write the machine-wide hooks as managed configuration into this directory")
	cmd.Flags().StringVar(&managedTerma, "managed-terma", "$HOME/.local/bin/terma", "with --managed-config: where terma is installed on the machines")
	cmd.Flags().BoolVar(&desktopGrant, "desktop-grant", false, "sign in with a code from Desktop")
	_ = cmd.Flags().MarkHidden("desktop-grant")
	return cmd
}

package cli

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

// launchCommand reports whether args run `terma launch`, which must start the agent's
// command whatever else fails.
func launchCommand(args []string) bool {
	return len(args) > 0 && args[0] == "launch"
}

func (app *App) newLaunchCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "launch <agent> [-- args...]",
		Short:  "Internal: start an agent's command without relay environment variables",
		Hidden: true,
		Args:   cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, ok := app.agents.Find[agents.Launched](args[0])
			if !ok {
				return fmt.Errorf("terma launch: %q is not a command terma starts", args[0])
			}
			name := a.LaunchCommand()
			path, err := exec.LookPath(name)
			if err != nil {
				// As the shell says it, with the shell's status.
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: command not found\n", name)
				return exitWith(127)
			}
			// The separator the shell function writes is terma's; the rest is the command's.
			rest := args[1:]
			if len(rest) > 0 && rest[0] == "--" {
				rest = rest[1:]
			}
			return execCommand(path, append([]string{name}, rest...), os.Environ())
		},
	}
	// Everything after the agent's name is the command's own, flags included.
	cmd.Flags().SetInterspersed(false)
	return cmd
}

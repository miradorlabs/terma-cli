package cli

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
)

func launchCommand(args []string) bool {
	return len(args) > 0 && args[0] == "launch"
}

func (app *App) newLaunchCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "launch <agent> [-- args...]",
		Short:  "Internal: start an agent's command with its relay exporter in the environment",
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
				fmt.Fprintf(cmd.ErrOrStderr(), "%s: command not found\n", name)
				return exitWith(127)
			}
			env := os.Environ()
			if cfg, ok := app.launchRelay(a); ok {
				set, unset := a.LaunchEnv(cfg)
				env = withEnv(env, set, unset)
			}
			rest := args[1:]
			if len(rest) > 0 && rest[0] == "--" {
				rest = rest[1:]
			}
			return execCommand(path, append([]string{name}, rest...), env)
		},
	}
	cmd.Flags().SetInterspersed(false)
	return cmd
}

func (app *App) launchRelay(a agents.Agent) (agents.RelayConfig, bool) {
	if app.stateDir == "" || shellrc.LaunchersOff() {
		return agents.RelayConfig{}, false
	}
	cfg, err := config.Load(app.dir, app.stateDir, config.Overrides{})
	if err != nil || !slices.ContainsFunc(agents.Selections(a), func(s string) bool { return slices.Contains(cfg.Harnesses, s) }) {
		return agents.RelayConfig{}, false
	}
	token, err := daemon.Token(app.stateDir)
	if err != nil || token == "" {
		return agents.RelayConfig{}, false
	}
	return agents.RelayConfig{Endpoint: "http://" + daemon.Addr(claim.Dir(app.stateDir)), Token: token}, true
}

func withEnv(env []string, set map[string]string, unset []string) []string {
	out := slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		_, replaced := set[key]
		return replaced || slices.Contains(unset, key)
	})
	for key, value := range set {
		out = append(out, key+"="+value)
	}
	return out
}

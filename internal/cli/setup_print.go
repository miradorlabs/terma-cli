package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

var printShells = []string{"zsh", "bash", "fish"}

func addPrintConfigFlags(cmd *cobra.Command, f *setupFlags) {
	cmd.Flags().BoolVar(&f.printConfig, "print-config", false, "print the agents' configuration for a config manager such as Home Manager, and exit without signing in or writing files")
	cmd.Flags().StringVar(&f.terma, "terma", "terma", "with --print-config: the terma the printed hooks run, by name on PATH or by full path")
	cmd.Flags().StringVar(&f.shell, "shell", "", "with --print-config: print the shell launcher for one shell only: "+strings.Join(printShells, ", "))
}

func checkPrintConfigFlags(cmd *cobra.Command, f setupFlags) error {
	if !f.printConfig {
		for _, name := range []string{"terma", "shell"} {
			if cmd.Flags().Changed(name) {
				return fmt.Errorf("--%s goes with --print-config", name)
			}
		}
		return nil
	}
	switch {
	case f.managedConfig != "":
		return errors.New("--print-config and --managed-config write different things: choose one")
	case f.desktopGrant:
		return errors.New("--desktop-grant signs this machine in: drop --print-config")
	case strings.TrimSpace(f.terma) == "" || strings.ContainsAny(f.terma, `/\`) && !filepath.IsAbs(f.terma) && !strings.HasPrefix(f.terma, "/"):
		return errors.New("--terma needs a name on PATH or a full path")
	case f.shell != "" && !slices.Contains(printShells, f.shell):
		return fmt.Errorf("--shell %q: want one of %s", f.shell, strings.Join(printShells, ", "))
	}
	return nil
}

func (app *App) printConfig(out io.Writer, f setupFlags) error {
	format, err := app.resolveFormat()
	if err != nil {
		return err
	}
	if format == output.FormatCSV {
		return errors.New("--print-config prints json, yaml or text, not csv")
	}
	addr := cmp.Or(f.relayAddr, claim.DefaultAddr)
	if err := checkRelayAddr(addr); err != nil {
		return err
	}
	chosen, err := app.declarativeAgents(f.harnesses)
	if err != nil {
		return err
	}
	req := agents.DeclarativeRequest{Terma: f.terma, Endpoint: "http://" + addr, Shell: f.shell}
	configs := make([]agents.DeclarativeConfig, 0, len(chosen))
	for _, a := range chosen {
		c, err := a.DeclarativeConfig(req)
		if err != nil {
			return fmt.Errorf("%s: %w", a.DisplayName(), err)
		}
		configs = append(configs, c)
	}
	switch format {
	case output.FormatJSON:
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(configs)
	case output.FormatYAML:
		return output.Render(out, format, output.Table{}, configs)
	}
	printConfigText(out, configs)
	return nil
}

func (app *App) declarativeAgents(harnesses string) ([]agents.Declarative, error) {
	all := app.agents.With[agents.Declarative]()
	if harnesses == "" {
		return all, nil
	}
	var names []string
	for _, a := range all {
		names = append(names, a.Name())
	}
	want := map[string]bool{}
	for name := range strings.SplitSeq(harnesses, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !slices.Contains(names, name) {
			return nil, fmt.Errorf("--harness %q: --print-config covers %s", name, strings.Join(names, ", "))
		}
		want[name] = true
	}
	if len(want) == 0 {
		return nil, fmt.Errorf("--harness %q names no agent", harnesses)
	}
	return slices.DeleteFunc(all, func(a agents.Declarative) bool { return !want[a.Name()] }), nil
}

func printConfigText(out io.Writer, configs []agents.DeclarativeConfig) {
	for i, c := range configs {
		if i > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprintf(out, "# %s\n", c.Agent)
		for _, file := range c.Files {
			how := "replace the file with this"
			if file.Merge {
				how = "merge this into the file"
			}
			fmt.Fprintf(out, "\n## %s (%s: %s)\n", file.Target, file.Format, how)
			if file.Note != "" {
				fmt.Fprintf(out, "Note: %s\n", file.Note)
			}
			fmt.Fprintln(out)
			fmt.Fprint(out, file.Content)
			if !strings.HasSuffix(file.Content, "\n") {
				fmt.Fprintln(out)
			}
		}
		for _, note := range c.Notes {
			fmt.Fprintf(out, "\nNote: %s\n", note)
		}
	}
}

func printConfigHint(agent, hookExe, addr string) string {
	args := []string{"terma", "setup", "--print-config", "--harness", agent}
	if hookExe != "" && hookExe != "terma" && !procinfo.IsNixStorePath(hookExe) {
		args = append(args, "--terma", shellWord(hookExe))
	}
	if addr != "" && addr != claim.DefaultAddr {
		args = append(args, "--relay-addr", shellWord(addr))
	}
	return "`" + strings.Join(args, " ") + "`"
}

func shellWord(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("/._-:+@", r)
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

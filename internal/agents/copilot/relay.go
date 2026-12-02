package copilot

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func (a Agent) ConfigureRelay(_ context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	var out agents.RelayResult
	roErrs, err := a.configureVSCode(cfg, &out)
	if err != nil {
		return out, err
	}
	roErrs = append(roErrs, configureCLI(&out)...)
	if len(out.Paths) == 0 {
		out.Pending = true
		if len(out.Notes) == 0 && len(roErrs) == 0 {
			out.Notes = append(out.Notes, "Found neither the "+command+" command nor a VS Code that Copilot has run in, so there is nothing of Copilot's to point at the relay yet. Run `terma setup` again once one is installed.")
		}
	}
	return out, errors.Join(roErrs...)
}

func (a Agent) configureVSCode(cfg agents.RelayConfig, out *agents.RelayResult) ([]error, error) {
	dirs := vscodeUserDirs(false)
	if variable, set := shellEndpoint(strings.TrimPrefix(cfg.Endpoint, "http://")); set {
		took := false
		for _, path := range a.undoPaths() {
			changed, _, err := a.disconnectVSCode(path, cfg.Token)
			if err != nil {
				out.Notes = append(out.Notes, err.Error())
			}
			took = took || changed
		}
		if len(dirs) == 0 && !took {
			return nil, nil
		}
		note := variable + " is exported in your shell, and VS Code reads it ahead of its settings: Copilot there exports where it says, not to the relay, and terma's settings would add what was said to that export. Terma wrote none of its settings into VS Code"
		if took {
			note += ", and took out the ones an earlier setup wrote; restart VS Code so it stops using them"
		}
		out.Notes = append(out.Notes, note+". Unset "+variable+" where VS Code starts, then run `terma setup` again.")
		return nil, nil
	}
	if len(dirs) == 0 {
		return nil, nil
	}
	var roErrs []error
	restart := false
	for _, dir := range dirs {
		path, changed, note, err := a.connectVSCode(dir, cfg)
		if errors.Is(err, config.ErrStateWrite) {
			return roErrs, err
		}
		if _, ok := config.ReadOnlyErrors(err); ok {
			roErrs = append(roErrs, err)
			continue
		}
		if err != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("Left %s alone, so Copilot in VS Code exports nothing: %v.", output.TildePath(path), err))
			continue
		}
		out.Paths = append(out.Paths, path)
		restart = restart || changed
		if note != "" {
			out.Notes = append(out.Notes, note)
		}
	}
	if names := shellTLS(); names != "" && len(out.Paths) > 0 {
		out.Pending = true
		out.Notes = append(out.Notes, names+" exported in your shell keeps Copilot in VS Code exporting to an https:// endpoint alone, so it sends nothing to the relay. Unset "+names+" where VS Code starts, then restart VS Code.")
		return roErrs, nil
	}
	if restart {
		out.Notes = append(out.Notes, "Restart VS Code so Copilot starts exporting there: it reads these settings as it starts.")
	}
	return roErrs, nil
}

func configureCLI(out *agents.RelayResult) []error {
	if _, err := exec.LookPath(command); err != nil {
		return nil
	}
	quiet := "the " + command + " command exports nothing when you start it yourself"
	if shellrc.LaunchersOff() {
		if _, err := shellrc.RemoveLauncher(command); err != nil {
			out.Notes = append(out.Notes, err.Error())
		}
		out.Notes = append(out.Notes, "TERMA_SHELL_LAUNCHERS=0 keeps terma's "+command+" function out of your shell: "+quiet+".")
		return nil
	}
	changed, err := shellrc.InstallLauncher(command)
	ros, readOnly := config.ReadOnlyErrors(err)
	switch {
	case errors.Is(err, shellrc.ErrNoShell):
		out.Notes = append(out.Notes, "Terma defines the function that starts "+command+" with its exporter for zsh, bash and fish only: "+quiet+".")
		return nil
	case err != nil && !readOnly:
		out.Notes = append(out.Notes, fmt.Sprintf("Could not write the %s function into your shell's startup file (%v): %s.", command, err, quiet))
		return nil
	}
	if rc, ok := shellrc.ShellRC(); ok {
		for _, path := range rc.Paths {
			if !slices.ContainsFunc(ros, func(ro *config.ReadOnlyError) bool { return ro.Path == path }) {
				out.Paths = append(out.Paths, path)
			}
		}
	}
	if len(changed) > 0 {
		out.Notes = append(out.Notes, fmt.Sprintf("Open a new terminal, or run `source %s`, so `%s` starts with its exporter.", output.TildePath(changed[0]), command))
	}
	if readOnly {
		return []error{err}
	}
	return nil
}

func (a Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	var out agents.RelayResult
	var errs []error
	for _, path := range a.undoPaths() {
		changed, skipped, err := a.disconnectVSCode(path, token)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if changed {
			out.Paths = append(out.Paths, path)
		}
		for _, key := range skipped {
			out.Notes = append(out.Notes, fmt.Sprintf("Did not restore %s in %s: it was changed after setup. Check it holds what you want.", key, output.TildePath(path)))
		}
	}
	removed, err := shellrc.RemoveLauncher(command)
	out.Paths = append(out.Paths, removed...)
	return out, errors.Join(append(errs, err)...)
}

func (Agent) RelayPointed(addr string) (pointed, known bool) {
	dirs := vscodeUserDirs(false)
	for _, dir := range dirs {
		if !vscodePointed(filepath.Join(dir, "settings.json"), addr) {
			_, blocked := shellEndpoint(addr)
			return false, !blocked
		}
	}
	if len(dirs) > 0 && shellTLS() != "" {
		return false, false
	}
	return len(dirs) > 0, len(dirs) > 0
}

func (Agent) RelayProblem(addr string) (detail, fix string, ok bool) {
	if variable, set := shellEndpoint(addr); set && len(vscodeUserDirs(false)) > 0 {
		return variable + " is exported in your shell, and VS Code reads it ahead of its settings, so Copilot in VS Code exports where it says and not to the relay",
			"unset " + variable + " where VS Code starts, then run `terma setup`", true
	}
	if names := shellTLS(); names != "" && len(vscodeUserDirs(false)) > 0 {
		return names + " exported in your shell keeps Copilot in VS Code exporting to an https:// endpoint alone, so it sends nothing to the relay",
			"unset " + names + " where VS Code starts, then restart VS Code", true
	}
	if _, err := exec.LookPath(command); err == nil && !shellrc.LauncherInstalled(command) {
		quiet := ", so the Copilot CLI exports nothing when you start it yourself"
		if shellrc.LaunchersOff() {
			return "TERMA_SHELL_LAUNCHERS=0 keeps terma's " + command + " function out of your shell" + quiet,
				"unset TERMA_SHELL_LAUNCHERS and run `terma setup`", true
		}
		if _, ok := shellrc.ShellRC(); !ok {
			return "terma defines its " + command + " function for zsh, bash and fish only" + quiet,
				"start " + command + " from zsh, bash or fish, where `terma setup` defines the function", true
		}
		return "your shell does not start " + command + " through terma" + quiet, "terma setup", true
	}
	return "", "", false
}

func (Agent) LaunchCommand() string { return command }

func (Agent) LaunchEnv(cfg agents.RelayConfig) (set map[string]string, unset []string) {
	unset = append([]string{
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL",
		"COPILOT_OTEL_ENDPOINT", "COPILOT_OTEL_EXPORTER_TYPE", "COPILOT_OTEL_FILE_EXPORTER_PATH",
	}, tlsVariables...)
	return map[string]string{
		"COPILOT_OTEL_ENABLED":                               "true",
		harness.EnvOTLPEndpoint:                              cfg.Endpoint + "/" + cfg.Token,
		harness.EnvOTLPProtocol:                              "http/json",
		"OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT": "true",
	}, unset
}

var (
	_ agents.RelayExporter = Agent{}
	_ agents.RelayChecker  = Agent{}
	_ agents.Launched      = Agent{}
)

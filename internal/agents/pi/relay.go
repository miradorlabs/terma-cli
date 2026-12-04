package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const (
	setupFix = "terma setup"

	restartNote = "A Pi already running, a T3 Code Pi thread included, loads terma's extension at its next start."
)

func (Agent) RelayRefusal(ctx context.Context) error {
	if why, old := tooOld(ctx); old {
		return errors.New(why)
	}
	return nil
}

func (a Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	if err := a.RelayRefusal(ctx); err != nil {
		return agents.RelayResult{}, err
	}
	path, err := extensionFile()
	if err != nil {
		return agents.RelayResult{}, err
	}
	if _, err := writeExtension(path, relayExtension(cfg)); err != nil {
		return agents.RelayResult{}, err
	}
	return agents.RelayResult{Paths: []string{path}, Notes: []string{restartNote}}, nil
}

func (Agent) UnconfigureRelay(context.Context, string) (agents.RelayResult, error) {
	path, err := extensionFile()
	if err != nil {
		return agents.RelayResult{}, err
	}
	return relayexport.RemoveOwn(path)
}

func (Agent) RelayPointed(addr string) (bool, bool) {
	d := detect(context.Background())
	if !d.Found {
		return false, false
	}
	_, _, problem := relayProblem(d, addr)
	return !problem, true
}

func (Agent) RelayProblem(addr string) (detail, fix string, problem bool) {
	d := detect(context.Background())
	if !d.Found {
		return "", "", false
	}
	return relayProblem(d, addr)
}

func relayProblem(d harness.Detection, addr string) (detail, fix string, problem bool) {
	if why, old := tooOldVersion(d.Version); old {
		return why, "upgrade Pi, then run terma setup", true
	}
	path, err := extensionFile()
	if err != nil {
		return "", "", false
	}
	cfg, current := extensionCurrent(path)
	if !current || !pointedAt(cfg, addr) {
		return "Pi's terma extension " + output.TildePath(path) + " is missing, not this terma's or not pointed at the local relay (Pi loads it from " +
			output.TildePath(filepath.Dir(filepath.Dir(path))) + ", PI_CODING_AGENT_DIR else ~/.pi/agent), so no hook claims Pi's sessions and nothing of them is exported", setupFix, true
	}
	commands := [][]string{cfg.HookCommand}
	if len(cfg.AuthCommand) > 0 {
		commands = append(commands, cfg.AuthCommand)
	}
	for _, cmd := range commands {
		if terma := cmd[0]; procinfo.IsNixStorePath(terma) {
			return "Pi's terma extension runs terma from a Nix store path that garbage collection can remove (" + output.TildePath(terma) + ")", nixStoreFix, true
		} else if !procinfo.Runnable(terma) {
			return "Pi's terma extension runs " + output.TildePath(terma) + ", which is not there or cannot be run, so Pi sessions are not recorded", setupFix, true
		}
	}
	return "", "", false
}

const nixStoreFix = "install terma into your Nix profile or Home Manager configuration, then run terma setup"

func (Agent) RelayTokenCurrent(token string) (tokenMatches, known bool) {
	path, err := extensionFile()
	if err != nil {
		return false, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	cfg, ok := readExtensionConfig(data)
	if !ok || cfg.Version != 1 {
		return false, false
	}
	bearer, ok := cfg.Headers["Authorization"]
	if !ok {
		return false, false
	}
	return bearer == "Bearer "+token, true
}

func extensionCurrent(path string) (*extensionConfig, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	cfg, ok := readExtensionConfig(data)
	if !ok || len(cfg.HookCommand) == 0 {
		return nil, false
	}
	want, err := renderExtension(*cfg)
	return cfg, err == nil && want == string(data)
}

func pointedAt(cfg *extensionConfig, addr string) bool {
	ep := strings.TrimRight(cfg.Endpoint, "/")
	return ep == "http://"+addr || strings.HasPrefix(ep, "http://"+addr+"/")
}

func agentDir() (string, error) {
	if d := os.Getenv("PI_CODING_AGENT_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".pi", "agent"), err
}

func extensionFile() (string, error) {
	dir, err := agentDir()
	return filepath.Join(dir, "extensions", "terma.ts"), err
}

func (Agent) HookPluginInstalled(addr string) bool {
	path, err := extensionFile()
	if err != nil {
		return false
	}
	cfg, current := extensionCurrent(path)
	if !current || !pointedAt(cfg, addr) {
		return false
	}
	commands := [][]string{cfg.HookCommand}
	if len(cfg.AuthCommand) > 0 {
		commands = append(commands, cfg.AuthCommand)
	}
	for _, cmd := range commands {
		if terma := cmd[0]; procinfo.IsNixStorePath(terma) || !procinfo.Runnable(terma) {
			return false
		}
	}
	return true
}

var (
	_ agents.HookPlugin        = Agent{}
	_ agents.RelayExporter     = Agent{}
	_ agents.RelayRefuser      = Agent{}
	_ agents.RelayChecker      = Agent{}
	_ agents.RelayTokenChecker = Agent{}
)

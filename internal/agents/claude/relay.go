package claude

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const nixStoreFix = "install terma into your Nix profile or Home Manager configuration, then run terma setup"

func (a Agent) ConfigureRelay(_ context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	return a.configureRelayFor(runtime.GOOS, cfg)
}

func (a Agent) configureRelayFor(goos string, cfg agents.RelayConfig) (agents.RelayResult, error) {
	if goos == "windows" {
		return relayexport.Native(exporter{dir: a.ConfigDir, goos: goos}, cfg)
	}
	terma := "terma"
	if len(cfg.HookCommand) > 0 && cfg.HookCommand[0] != "" {
		terma = cfg.HookCommand[0]
	}
	return relayexport.Native(exporter{dir: a.ConfigDir, helperCommand: relayAuthHeaderCommand(terma), goos: goos}, cfg)
}

func (a Agent) UnconfigureRelay(context.Context, string) (agents.RelayResult, error) {
	return relayexport.Unnative(exporter{dir: a.ConfigDir})
}

func (a Agent) RelayPointed(addr string) (bool, bool) {
	return relayexport.NativePointed(exporter{dir: a.ConfigDir}, addr), true
}

func (a Agent) RelayProblem(addr string) (detail, fix string, ok bool) {
	return a.relayProblemFor(runtime.GOOS, addr)
}

func (a Agent) relayProblemFor(goos, addr string) (detail, fix string, ok bool) {
	c := exporter{dir: a.ConfigDir, goos: goos}
	st, err := c.Status()
	if err != nil || strings.TrimRight(st.Endpoint, "/") != "http://"+addr {
		return "", "", false
	}
	s, err := loadSettings(st.ConfigPath)
	if err != nil {
		return "", "", false
	}
	for _, conflict := range st.Conflicts {
		if conflict.Advisory {
			continue
		}
		detail := "Claude Code's " + conflict.Key + " " + conflict.Reason
		if conflict.Clearable {
			return detail, "terma setup", true
		}
		if conflict.Scope == harness.ScopeEnvironment {
			return detail, "unset " + conflict.Key + " in your shell profile", true
		}
		return detail, "remove " + conflict.Key + " from that Claude Code settings file", true
	}
	helper := stringSetting(s.root, claudeOtelHeadersHelper)
	if helper == "" && s.env[harness.EnvOTLPHeaders] == "" {
		return "Claude Code has no relay authentication configured", "terma setup", true
	}
	if goos == "windows" {
		return "", "", false
	}
	if bin, own := relayHelperBinary(helper); own {
		if procinfo.IsNixStorePathFor(goos, bin) {
			return "Claude Code's otelHeadersHelper points to a Nix store path that garbage collection can remove (" + output.TildePath(bin) + ")", nixStoreFix, true
		}
		if !runnable(bin) {
			return "Claude Code's otelHeadersHelper points to a missing or non-executable terma binary (" + output.TildePath(bin) + ")", "terma setup", true
		}
	}
	if data, err := os.ReadFile(st.ConfigPath); err == nil {
		for _, p := range hookmgr.TermaPaths(data) {
			if procinfo.IsNixStorePathFor(goos, p) {
				return "Claude Code's hooks run terma from a Nix store path that garbage collection can remove (" + output.TildePath(p) + ")", nixStoreFix, true
			}
		}
	}
	return "", "", false
}

func runnable(bin string) bool {
	path, err := exec.LookPath(bin)
	if err != nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
}

var (
	_ agents.RelayExporter = Agent{}
	_ agents.RelayChecker  = Agent{}
)

func (Agent) Tool() string { return "claude-code" }

var _ agents.Labeled = Agent{}

package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/ui/prompt"
)

func savedAgents(t *testing.T) []string {
	t.Helper()
	file, err := config.LoadFile(testApp.dir)
	if err != nil || file.Profiles[config.DefaultProfile] == nil {
		t.Fatalf("config.json = %+v, %v", file, err)
	}
	return file.Profiles[config.DefaultProfile].Harnesses
}

func TestSetupYesKeepsAgentsWhoseCommandIsNotOnPath(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if testApp.detectedAgents(context.Background())["opencode"] {
		t.Fatal("OpenCode is detected with an empty PATH, so this test proves nothing")
	}
	if out, err := runTerma(t, "setup", "--harness", "opencode"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	plugin := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "opencode", "plugins", "terma.js")
	if _, err := os.Stat(plugin); err != nil {
		t.Fatalf("setup wrote no plugin: %v", err)
	}
	out, err := runTerma(t, "setup", "--yes", "--no-browser")
	if err != nil {
		t.Fatalf("setup --yes: %v\n%s", err, out)
	}
	if !slices.Contains(savedAgents(t), "opencode") {
		t.Errorf("setup --yes dropped OpenCode, saved %v\n%s", savedAgents(t), out)
	}
	if _, err := os.Stat(plugin); err != nil {
		t.Errorf("setup --yes removed OpenCode's plugin: %v", err)
	}
}

func TestSetupPickerTicksAgentsChosenEarlier(t *testing.T) {
	form := testApp.harnessSelectionForm(map[string]bool{"claude": true}, []string{"claude", "codex"})
	got := map[string]prompt.Item{}
	for i, a := range testApp.harnessSelectionAgents() {
		got[a.Name()] = form.Items[i]
	}
	if it := got["claude"]; !it.Selected || it.Detail != "detected" {
		t.Errorf("claude row = %+v", it)
	}
	if it := got["codex"]; !it.Selected || it.Detail != "chosen earlier" {
		t.Errorf("codex row = %+v", it)
	}
	if it := got["pi"]; it.Selected {
		t.Errorf("pi row = %+v, want it unticked", it)
	}
}

func TestSetupYesLeavesOutASavedAgentTooOldToConnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for the agent")
	}
	for command, version := range map[string]string{"agy": "1.1.0", "grok": "grok 1.0.1", "omp": "omp/18.17.0", "opencode": "1.15.0", "pi": "1.4.0"} {
		agent := command
		if command == "agy" {
			agent = "antigravity"
		}
		t.Run(agent, func(t *testing.T) {
			setupMachine(t, newFakeAuth(t))
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			if out, err := runTerma(t, "setup", "--harness", "claude,"+agent); err != nil {
				t.Fatalf("setup: %v\n%s", err, out)
			}
			if err := os.WriteFile(filepath.Join(bin, command), []byte("#!/bin/sh\necho "+version+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			out, err := runTerma(t, "setup", "--yes", "--no-browser")
			if err != nil {
				t.Fatalf("an old agent stopped setup for the others: %v\n%s", err, out)
			}
			if got := savedAgents(t); !slices.Contains(got, "claude") || slices.Contains(got, agent) {
				t.Errorf("saved agents = %v, want claude and not %s\n%s", got, agent, out)
			}
		})
	}
}

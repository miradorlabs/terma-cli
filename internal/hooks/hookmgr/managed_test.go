package hookmgr

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFakeBinary(t *testing.T, path string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInspectManagedHooks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	writeFakeBinary(t, filepath.Join(home, ".local", "bin", "terma"), 0o755)
	directBin := writeFakeBinary(t, filepath.Join(t.TempDir(), "bin", "terma"), 0o755)
	renamedBin := writeFakeBinary(t, filepath.Join(t.TempDir(), "opt", "bin", "terma-cli"), 0o755)
	winExeBin := writeFakeBinary(t, filepath.Join(t.TempDir(), "Program Files", "Terma", "TERMA.EXE"), 0o755)
	exterminateBin := writeFakeBinary(t, filepath.Join(t.TempDir(), "bin", "exterminate"), 0o755)
	nonExecBin := writeFakeBinary(t, filepath.Join(t.TempDir(), "nonexec", "terma"), 0o644)
	missingBin := filepath.Join(t.TempDir(), "missing", "terma")
	nixBin := "/nix/store/00000000000000000000000000000000-terma/bin/terma"

	cmd := ManagedHookCommand("$HOME/.local/bin/terma")("codex-stop")
	cmdBraced := ManagedHookCommand("${HOME}/.local/bin/terma")("codex-stop")
	cmdRenamed := ManagedHookCommand(renamedBin)("codex-stop")
	cmdExterminate := ManagedHookCommand(exterminateBin)("codex-stop")
	cmdMissing := ManagedHookCommand(missingBin)("codex-stop")
	cmdNonExec := ManagedHookCommand(nonExecBin)("codex-stop")
	cmdNix := ManagedHookCommand(nixBin)("codex-stop")
	echoWrapped := ManagedHookCommand("/bin/echo")("codex-stop")

	quotedWinExe := `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(winExeBin) + `" hook --user session-start`

	cases := []struct {
		name     string
		path     string
		data     string
		want     ManagedHooksState
		unixOnly bool
	}{
		{
			name: "active toml managed hooks",
			path: "/etc/codex/requirements.toml",
			data: "# managed\n[hooks]\n\n[[hooks.Stop]]\n\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = " + jsonString(cmd) + "\ntimeout = 3\n",
			want: ManagedHooksActive,
		},
		{
			name: "commented out toml hook",
			path: "/etc/codex/requirements.toml",
			data: "# terma hook --user codex-stop\n# [hooks]\n# [[hooks.Stop.hooks]]\n# command = \"terma hook --user codex-stop\"\n",
			want: ManagedHooksNone,
		},
		{
			name: "toml non-hook string",
			path: "/etc/codex/requirements.toml",
			data: "[other]\nnote = \"terma hook --user codex-stop\"\n",
			want: ManagedHooksNone,
		},
		{
			name: "toml disabled handler",
			path: "/etc/codex/requirements.toml",
			data: "[hooks]\n[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = " + jsonString(cmd) + "\nenabled = false\n",
			want: ManagedHooksNone,
		},
		{
			name: "toml disabled group",
			path: "/etc/codex/requirements.toml",
			data: "[hooks]\n[[hooks.Stop]]\nenabled = false\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = " + jsonString(cmd) + "\n",
			want: ManagedHooksNone,
		},
		{
			name: "toml non-command type",
			path: "/etc/codex/requirements.toml",
			data: "[hooks]\n[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"prompt\"\ncommand = " + jsonString(cmd) + "\n",
			want: ManagedHooksNone,
		},
		{
			name: "invalid toml",
			path: "/etc/codex/requirements.toml",
			data: "[hooks\ncommand = \"terma hook --user codex-stop\"\n",
			want: ManagedHooksNone,
		},
		{
			name: "active json managed hooks with $HOME",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `,"timeout":10}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "active json managed hooks with ${HOME}",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmdBraced) + `,"timeout":10}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "single-quoted $HOME does not expand",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"'$HOME/.local/bin/terma' hook --user session-start"}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "missing binary rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmdMissing) + `}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name:     "non-executable binary rejected",
			path:     "/etc/claude-code/managed-settings.json",
			data:     `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmdNonExec) + `}]}]}}`,
			want:     ManagedHooksNone,
			unixOnly: true,
		},
		{
			name:     "nix store path rejected",
			path:     "/etc/claude-code/managed-settings.json",
			data:     `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmdNix) + `}]}]}}`,
			want:     ManagedHooksNone,
			unixOnly: true,
		},
		{
			name: "direct command in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(directBin+" hook --user session-start") + `}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "renamed terma-cli wrapped command in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmdRenamed) + `}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "renamed terma-cli direct command in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(renamedBin+" hook --user session-start") + `}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "renamed terma-cli exec-form command in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString(renamedBin) + `,"args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "renamed terma-cli exec-form quoted command rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString(`"`+renamedBin+`"`) + `,"args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "unrelated binary containing terma substring rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmdExterminate) + `}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "direct windows exe command in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(quotedWinExe) + `}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "exec-form command and args in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString(directBin) + `,"args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "exec-form does not expand $HOME",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"$HOME/.local/bin/terma","args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "exec-form missing binary rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString(missingBin) + `,"args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "exec-form non-terma executable rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/bin/echo","args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "exec-form missing user flag rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString(directBin) + `,"args":["hook","stop"]}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "exec-form empty args does not fall back to shell matcher",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"terma hook --user stop","args":[]}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "exec-form quoted command rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString(`"`+directBin+`"`) + `,"args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "unquoted leading hash shell comment rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString("#"+directBin+" hook --user stop") + `}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "non-terma direct command echo rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo hook --user stop"}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "non-terma wrapped command echo rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString(echoWrapped) + `}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "json disableAllHooks returns disabled",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"disableAllHooks":true,"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `}]}]}}`,
			want: ManagedHooksDisabled,
		},
		{
			name: "json disableAllHooks alone returns disabled",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"disableAllHooks":true}`,
			want: ManagedHooksDisabled,
		},
		{
			name: "json allowManagedHooksOnly alone returns disabled",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"allowManagedHooksOnly":true}`,
			want: ManagedHooksDisabled,
		},
		{
			name: "json allowManagedHooksOnly with missing binary returns disabled",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"allowManagedHooksOnly":true,"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmdMissing) + `}]}]}}`,
			want: ManagedHooksDisabled,
		},
		{
			name: "json allowManagedHooksOnly with active runnable hook returns active",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"allowManagedHooksOnly":true,"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "json disableAllHooks overrides allowManagedHooksOnly and active hook",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"disableAllHooks":true,"allowManagedHooksOnly":true,"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `}]}]}}`,
			want: ManagedHooksDisabled,
		},
		{
			name: "commented out jsonc hook",
			path: "/etc/claude-code/managed-settings.json",
			data: "{\n  // \"hooks\":{\"SessionStart\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"terma hook --user session-start\"}]}]}\n}\n",
			want: ManagedHooksNone,
		},
		{
			name: "json non-hook field",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"command":"terma hook --user session-start"}`,
			want: ManagedHooksNone,
		},
		{
			name: "unknown extension",
			path: "/etc/codex/requirements.txt",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `}]}]}}`,
			want: ManagedHooksNone,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unixOnly && runtime.GOOS == "windows" {
				t.Skip("unix-specific file mode or Nix path")
			}
			if got := InspectManagedHooks(tc.path, []byte(tc.data)); got != tc.want {
				t.Errorf("InspectManagedHooks(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

func TestInspectManagedHookFiles(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, filepath.Join(dir, "bin", "terma"), 0o755)
	activeCmd := ManagedHookCommand(bin)("stop")

	managedOnlyFile := filepath.Join(dir, "managed-only.json")
	activeFile := filepath.Join(dir, "active.json")
	disabledFile := filepath.Join(dir, "disabled.json")
	commentedFile := filepath.Join(dir, "commented.toml")

	for path, content := range map[string]string{
		managedOnlyFile: `{"allowManagedHooksOnly":true}`,
		activeFile:      `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":` + jsonString(activeCmd) + `}]}]}}`,
		disabledFile:    `{"disableAllHooks":true}`,
		commentedFile:   "# terma hook --user stop\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if got := InspectManagedHookFiles([]string{commentedFile}); got != ManagedHooksNone {
		t.Errorf("commented file = %v, want ManagedHooksNone", got)
	}
	if got := InspectManagedHookFiles([]string{managedOnlyFile}); got != ManagedHooksDisabled {
		t.Errorf("managed-only file = %v, want ManagedHooksDisabled", got)
	}
	if got := InspectManagedHookFiles([]string{managedOnlyFile, activeFile}); got != ManagedHooksActive {
		t.Errorf("managed-only + active file = %v, want ManagedHooksActive", got)
	}
	if got := InspectManagedHookFiles([]string{disabledFile, activeFile}); got != ManagedHooksDisabled {
		t.Errorf("disabled + active file = %v, want ManagedHooksDisabled", got)
	}
}

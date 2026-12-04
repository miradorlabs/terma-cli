package hookmgr

import "testing"

func TestInspectManagedHooks(t *testing.T) {
	t.Parallel()
	cmd := ManagedHookCommand("$HOME/.local/bin/terma")("codex-stop")
	echoWrapped := ManagedHookCommand("/bin/echo")("codex-stop")
	cases := []struct {
		name string
		path string
		data string
		want ManagedHooksState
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
			name: "active json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `,"timeout":10}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "direct command in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"/usr/local/bin/terma hook --user session-start"}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "direct windows exe command in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"\"C:\\Program Files\\Terma\\TERMA.EXE\" hook --user session-start"}]}]}}`,
			want: ManagedHooksActive,
		},
		{
			name: "exec-form command and args in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/usr/local/bin/terma","args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksActive,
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
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/usr/local/bin/terma","args":["hook","stop"]}]}]}}`,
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
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"\"/usr/local/bin/terma\"","args":["hook","--user","stop"]}]}]}}`,
			want: ManagedHooksNone,
		},
		{
			name: "unquoted leading hash shell comment rejected",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"#/usr/local/bin/terma hook --user stop"}]}]}}`,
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
			t.Parallel()
			if got := InspectManagedHooks(tc.path, []byte(tc.data)); got != tc.want {
				t.Errorf("InspectManagedHooks(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

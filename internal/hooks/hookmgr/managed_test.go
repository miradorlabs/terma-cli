package hookmgr

import "testing"

func TestHasActiveManagedHooks(t *testing.T) {
	t.Parallel()
	cmd := ManagedHookCommand("$HOME/.local/bin/terma")("codex-stop")
	cases := []struct {
		name string
		path string
		data string
		want bool
	}{
		{
			name: "active toml managed hooks",
			path: "/etc/codex/requirements.toml",
			data: "# managed\n[hooks]\n\n[[hooks.Stop]]\n\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = " + jsonString(cmd) + "\ntimeout = 3\n",
			want: true,
		},
		{
			name: "commented out toml hook",
			path: "/etc/codex/requirements.toml",
			data: "# terma hook --user codex-stop\n# [hooks]\n# [[hooks.Stop.hooks]]\n# command = \"terma hook --user codex-stop\"\n",
			want: false,
		},
		{
			name: "toml non-hook string",
			path: "/etc/codex/requirements.toml",
			data: "[other]\nnote = \"terma hook --user codex-stop\"\n",
			want: false,
		},
		{
			name: "toml disabled handler",
			path: "/etc/codex/requirements.toml",
			data: "[hooks]\n[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = " + jsonString(cmd) + "\nenabled = false\n",
			want: false,
		},
		{
			name: "toml disabled group",
			path: "/etc/codex/requirements.toml",
			data: "[hooks]\n[[hooks.Stop]]\nenabled = false\n[[hooks.Stop.hooks]]\ntype = \"command\"\ncommand = " + jsonString(cmd) + "\n",
			want: false,
		},
		{
			name: "toml non-command type",
			path: "/etc/codex/requirements.toml",
			data: "[hooks]\n[[hooks.Stop]]\n[[hooks.Stop.hooks]]\ntype = \"prompt\"\ncommand = " + jsonString(cmd) + "\n",
			want: false,
		},
		{
			name: "invalid toml",
			path: "/etc/codex/requirements.toml",
			data: "[hooks\ncommand = \"terma hook --user codex-stop\"\n",
			want: false,
		},
		{
			name: "active json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `,"timeout":10}]}]}}`,
			want: true,
		},
		{
			name: "direct command in json managed hooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"/usr/local/bin/terma hook --user session-start"}]}]}}`,
			want: true,
		},
		{
			name: "json disableAllHooks",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"disableAllHooks":true,"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `}]}]}}`,
			want: false,
		},
		{
			name: "commented out jsonc hook",
			path: "/etc/claude-code/managed-settings.json",
			data: "{\n  // \"hooks\":{\"SessionStart\":[{\"hooks\":[{\"type\":\"command\",\"command\":\"terma hook --user session-start\"}]}]}\n}\n",
			want: false,
		},
		{
			name: "json non-hook field",
			path: "/etc/claude-code/managed-settings.json",
			data: `{"command":"terma hook --user session-start"}`,
			want: false,
		},
		{
			name: "unknown extension",
			path: "/etc/codex/requirements.txt",
			data: `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":` + jsonString(cmd) + `}]}]}}`,
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := HasActiveManagedHooks(tc.path, []byte(tc.data)); got != tc.want {
				t.Errorf("HasActiveManagedHooks(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

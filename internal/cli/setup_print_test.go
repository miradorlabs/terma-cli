package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

func printed(t *testing.T, args ...string) []agents.DeclarativeConfig {
	t.Helper()
	stdout, stderr, err := termaRun{}.exec(t, append([]string{"setup", "--print-config", "-o", "json"}, args...)...)
	if err != nil || stderr != "" {
		t.Fatalf("print-config %v: %v, stderr %q", args, err, stderr)
	}
	var out []agents.DeclarativeConfig
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("print-config %v printed %q: %v", args, stdout, err)
	}
	return out
}

func TestSetupPrintConfig(t *testing.T) {
	relaySandbox(t)
	all := printed(t)
	var names []string
	for _, c := range all {
		names = append(names, c.Agent)
	}
	if strings.Join(names, ",") != "claude,codex,copilot,omp,pi,antigravity,grok,muse" {
		t.Fatalf("agents %v", names)
	}
	one := printed(t, "--harness", "pi")
	if len(one) != 1 || one[0].Agent != "pi" || !strings.Contains(one[0].Files[0].Content, `"authCommand":["terma","relay","auth-header","--json"]`) {
		t.Fatalf("one harness printed %+v", one)
	}
	two := printed(t, "--harness", "grok, claude")
	if len(two) != 2 || two[0].Agent != "claude" || two[1].Agent != "grok" {
		t.Fatalf("two harnesses printed in the wrong order: %v, %v", two[0].Agent, two[1].Agent)
	}
	zsh := printed(t, "--harness", "copilot", "--shell", "zsh", "--terma", "/opt/terma/bin/terma", "--relay-addr", "127.0.0.1:4319")
	if files := zsh[0].Files; len(files) != 2 || files[1].Target != "~/.zshrc" ||
		!strings.Contains(files[0].Content, "[ -x '/opt/terma/bin/terma' ]") {
		t.Fatalf("copilot for zsh printed %+v", zsh)
	}
	if pi := printed(t, "--harness", "pi", "--relay-addr", "127.0.0.1:4319"); !strings.Contains(pi[0].Files[0].Content, `"endpoint":"http://127.0.0.1:4319"`) {
		t.Fatal("--relay-addr did not reach the printed endpoint")
	}
	yamlOut, err := runTerma(t, "setup", "--print-config", "-o", "yaml", "--harness", "pi")
	if err != nil || !strings.Contains(yamlOut, "- agent: pi") || strings.Contains(yamlOut, "note:") || strings.Contains(yamlOut, "notes:") {
		t.Fatalf("yaml output %q, %v", yamlOut, err)
	}
	out, err := runTerma(t, "setup", "--print-config", "-o", "table", "--harness", "omp")
	if err != nil || !strings.Contains(out, "# omp") || !strings.Contains(out, "## ~/.omp/agent/extensions/terma-omp.ts") {
		t.Fatalf("text output %q, %v", out, err)
	}
	if strings.Contains(out, "Waiting") || strings.Contains(out, "signed in") {
		t.Fatalf("print-config said more than the configuration: %q", out)
	}
}

func TestSetupPrintConfigReadsNoMachineState(t *testing.T) {
	relaySandbox(t)
	want := printed(t)
	dir, err := daemon.Dir(testApp.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, daemon.AddrFile), []byte("127.0.0.1:4999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeRelayToken(t, testApp.stateDir, "CANARY-RELAY-TOKEN")
	saved := testApp.hookExecutable
	t.Cleanup(func() { testApp.hookExecutable = saved })
	for _, exe := range []string{"/opt/a/terma", "/home/dev/.nix-profile/bin/terma"} {
		testApp.hookExecutable = func() (string, error) { return exe, nil }
		got := printed(t)
		a, _ := json.Marshal(want)
		b, _ := json.Marshal(got)
		if string(a) != string(b) {
			t.Fatalf("print-config changed with the machine's relay address or terma path %s", exe)
		}
		if strings.Contains(string(b), "CANARY-RELAY-TOKEN") || strings.Contains(string(b), "4999") {
			t.Fatal("print-config read the machine's relay state")
		}
	}
}

func TestSetupPrintConfigRefusesConflicts(t *testing.T) {
	relaySandbox(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"setup", "--terma", "/x"}, "--terma goes with --print-config"},
		{[]string{"setup", "--shell", "zsh"}, "--shell goes with --print-config"},
		{[]string{"setup", "--print-config", "--managed-config", t.TempDir()}, "choose one"},
		{[]string{"setup", "--print-config", "--desktop-grant", "-y", "--org", "00000000-0000-0000-0000-000000000000", "-p", "00000000-0000-0000-0000-000000000000"}, "drop --print-config"},
		{[]string{"setup", "--print-config", "--shell", "tcsh"}, "want one of zsh, bash, fish"},
		{[]string{"setup", "--print-config", "--terma", " "}, "--terma needs"},
		{[]string{"setup", "--print-config", "--terma", "./bin/terma"}, "--terma needs a name on PATH or a full path"},
		{[]string{"setup", "--print-config", "--harness", " , "}, "names no agent"},
		{[]string{"setup", "--print-config", "--harness", " "}, "names no agent"},
		{[]string{"setup", "--print-config", "--harness", "dsh"}, "--print-config covers"},
		{[]string{"setup", "--print-config", "--relay-addr", "10.0.0.1:80"}, "loopback"},
		{[]string{"setup", "--print-config", "-o", "csv"}, "not csv"},
		{[]string{"setup", "--harness", "claude", "--relay-addr", "127.0.0.1:4320"}, "without --harness"},
	} {
		out, err := runTerma(t, c.args...)
		if err == nil || !strings.Contains(err.Error()+out, c.want) {
			t.Errorf("%v: %v %q, want an error naming %q", c.args, err, out, c.want)
		}
	}
}

func TestOnlyPrintConfigRunsWithoutDirectories(t *testing.T) {
	relaySandbox(t)
	dirErr := errors.New("resolve home directory: $HOME is not defined")
	testApp.dirErr = dirErr
	t.Cleanup(func() { testApp.dirErr = nil })
	for _, args := range [][]string{
		{"setup", "--print-config", "--harness", "pi"},
		{"login", "--print-config", "--harness", "pi"},
		{"setup", "--print-config=false", "--print-config", "--harness", "pi"},
	} {
		if _, err := runTerma(t, args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"setup"},
		{"setup", "--print-config=false"},
		{"setup", "--print-config", "--print-config=false"},
		{"login"},
		{"relay", "setup"},
		{"doctor"},
	} {
		if _, err := runTerma(t, args...); !errors.Is(err, dirErr) {
			t.Errorf("%v: %v, want the directory error", args, err)
		}
	}
	if _, err := runTerma(t, "setup", "--", "--print-config"); err == nil {
		t.Error("setup -- --print-config ran")
	}
}

func TestPrintConfigHint(t *testing.T) {
	for _, c := range []struct {
		exe, addr, want string
	}{
		{"", "", "`terma setup --print-config --harness pi`"},
		{"terma", "127.0.0.1:43180", "`terma setup --print-config --harness pi`"},
		{"/home/dev/.nix-profile/bin/terma", "127.0.0.1:4319", "`terma setup --print-config --harness pi --terma /home/dev/.nix-profile/bin/terma --relay-addr 127.0.0.1:4319`"},
		{"/nix/store/abc-terma/bin/terma", "", "`terma setup --print-config --harness pi`"},
		{"/Users/Jo O'Neil/bin/terma", "", "`terma setup --print-config --harness pi --terma '/Users/Jo O'\\''Neil/bin/terma'`"},
	} {
		if got := printConfigHint("pi", c.exe, c.addr); got != c.want {
			t.Errorf("printConfigHint(%q, %q) = %s, want %s", c.exe, c.addr, got, c.want)
		}
	}
}

func TestReadOnlyHintsTellDeclarativeFilesFromTokenFiles(t *testing.T) {
	relaySandbox(t)
	saved := testApp.hookExecutable
	t.Cleanup(func() { testApp.hookExecutable = saved })
	testApp.hookExecutable = func() (string, error) { return "/home/dev/.nix-profile/bin/terma", nil }
	lookup := func(name string) agents.Agent {
		a, ok := testApp.agents.Lookup(name)
		if !ok {
			t.Fatalf("no agent %s", name)
		}
		return a
	}
	for _, c := range []struct {
		agent, path, want string
	}{
		{"claude", "/elsewhere/claude/settings.json", "--print-config --harness claude --terma /home/dev/.nix-profile/bin/terma"},
		{"codex", "/home/dev/.codex/hooks.json", "--print-config --harness codex"},
		{"copilot", "/home/dev/.bash_profile", "--print-config --harness copilot"},
		{"codex", "/home/dev/.codex/config.toml", "terma keeps the local relay's token there. Make it writable"},
		{"omp", "/home/dev/.omp/agent/.env", "terma keeps the local relay's token there"},
		{"dsh", "/home/dev/.dsh/plugins/terma-relay.mjs", "Update it in your config manager"},
	} {
		if got := testApp.readOnlyAgentHint(lookup(c.agent), c.path, "127.0.0.1:43180"); !strings.Contains(got, c.want) {
			t.Errorf("%s %s: %q, want %q", c.agent, c.path, got, c.want)
		}
	}
}

func TestPrintConfigShapeForNixTerma(t *testing.T) {
	relaySandbox(t)
	writeRelayToken(t, testApp.stateDir, "CANARY-RELAY-TOKEN")
	t.Setenv("TERMA_API_KEY", "ter_srv_CANARY_PRINT_SECRET")
	testApp.dirErr = errors.New("resolve home directory: $HOME is not defined")
	t.Cleanup(func() { testApp.dirErr = nil })
	const pathToken, bareToken = "/__TERMA_PATH_PLACEHOLDER__", "__TERMA_BARE_PLACEHOLDER__"
	path := printed(t, "--terma="+pathToken, "--relay-addr=127.0.0.1:43180")
	bare := printed(t, "--terma="+bareToken, "--relay-addr=127.0.0.1:43180")
	type file struct {
		agent, target, format string
		merge                 bool
	}
	want := []file{
		{"claude", "~/.claude/settings.json", "json", true},
		{"codex", "~/.codex/hooks.json", "json", true},
		{"copilot", "~/.copilot/hooks/terma.json", "json", false},
		{"copilot", "~/.zshrc", "sh", true},
		{"copilot", "~/.bashrc", "sh", true},
		{"copilot", "~/.config/fish/conf.d/terma.fish", "fish", true},
		{"omp", "~/.omp/agent/extensions/terma-omp.ts", "ts", false},
		{"pi", "~/.pi/agent/extensions/terma.ts", "ts", false},
		{"antigravity", "~/.gemini/config/hooks.json", "json", true},
		{"antigravity", "~/.gemini/antigravity-cli/settings.json", "json", true},
		{"grok", "~/.grok/hooks/terma.json", "json", false},
		{"muse", "~/.config/muse/settings.json", "json", true},
	}
	for _, render := range [][]agents.DeclarativeConfig{path, bare} {
		var got []file
		for _, c := range render {
			for _, f := range c.Files {
				got = append(got, file{c.Agent, f.Target, f.Format, f.Merge})
			}
		}
		if len(got) != len(want) {
			t.Fatalf("files %+v, want %+v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("file %d: %+v, want %+v", i, got[i], want[i])
			}
		}
	}
	content := func(render []agents.DeclarativeConfig, target string) string {
		for _, c := range render {
			for _, f := range c.Files {
				if f.Target == target {
					return f.Content
				}
			}
		}
		t.Fatalf("no %s", target)
		return ""
	}
	for _, target := range []string{"~/.claude/settings.json", "~/.codex/hooks.json", "~/.gemini/config/hooks.json"} {
		for _, c := range []struct {
			render []agents.DeclarativeConfig
			token  string
		}{{path, pathToken}, {bare, bareToken}} {
			body := content(c.render, target)
			var parsed map[string]any
			if err := json.Unmarshal([]byte(body), &parsed); err != nil {
				t.Fatalf("%s is not JSON: %v", target, err)
			}
			quoted := "'" + c.token + "'"
			if !strings.Contains(body, quoted) || strings.Contains(strings.ReplaceAll(body, quoted, ""), c.token) {
				t.Errorf("%s names %s other than single-quoted:\n%s", target, c.token, body)
			}
			if !strings.Contains(body, "127.0.0.1:43180") && target == "~/.claude/settings.json" {
				t.Errorf("%s lost the relay endpoint", target)
			}
		}
	}
	var claude map[string]any
	if err := json.Unmarshal([]byte(content(path, "~/.claude/settings.json")), &claude); err != nil {
		t.Fatal(err)
	}
	if claude["statusLine"] == nil || claude["otelHeadersHelper"] == nil || claude["env"] == nil || claude["hooks"] == nil {
		t.Errorf("claude settings keys changed: %v", claude)
	}
	for _, target := range []string{"~/.zshrc", "~/.bashrc", "~/.config/fish/conf.d/terma.fish"} {
		a, b := content(path, target), content(bare, target)
		if a != b || strings.Contains(a, "PLACEHOLDER") || strings.Contains(a, "43180") || !strings.Contains(a, "terma launch copilot") {
			t.Errorf("%s differs between renders or names a path or endpoint:\n%s\n%s", target, a, b)
		}
	}
	all, _ := json.Marshal([]any{path, bare})
	for _, secret := range []string{"CANARY-RELAY-TOKEN", "ter_srv_", "Bearer"} {
		if strings.Contains(string(all), secret) {
			t.Errorf("print-config printed %q", secret)
		}
	}
}

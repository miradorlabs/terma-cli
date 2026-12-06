package contract

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

var declarativeAgents = []string{"claude", "codex", "copilot", "omp", "pi", "antigravity", "grok", "muse"}

var declarativeRequest = agents.DeclarativeRequest{Terma: terma, Endpoint: "http://127.0.0.1:43180"}

func declaratives(t *testing.T) []agents.Declarative {
	t.Helper()
	all := builtin.Agents("").With[agents.Declarative]()
	var names []string
	for _, a := range all {
		names = append(names, a.Name())
	}
	if !slices.Equal(names, declarativeAgents) {
		t.Fatalf("agents with a declarative configuration = %v, want %v", names, declarativeAgents)
	}
	return all
}

func render(t *testing.T, req agents.DeclarativeRequest) []byte {
	t.Helper()
	var out []agents.DeclarativeConfig
	for _, a := range declaratives(t) {
		c, err := a.DeclarativeConfig(req)
		if err != nil {
			t.Fatalf("%s: %v", a.Name(), err)
		}
		out = append(out, c)
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDeclarativeConfigs(t *testing.T) {
	for _, a := range declaratives(t) {
		t.Run(a.Name(), func(t *testing.T) {
			c, err := a.DeclarativeConfig(declarativeRequest)
			if err != nil {
				t.Fatal(err)
			}
			if c.Agent != a.Name() || len(c.Files) == 0 {
				t.Fatalf("config %+v", c)
			}
			files := map[string][]byte{}
			meta := c
			meta.Files = slices.Clone(c.Files)
			for i, f := range c.Files {
				if !strings.HasPrefix(f.Target, "~/") || f.Content == "" || f.Format == "" {
					t.Errorf("file %+v", f)
				}
				files[strings.TrimPrefix(f.Target, "~/")] = []byte(f.Content)
				meta.Files[i].Content = ""
			}
			data, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			files["meta.json"] = append(data, '\n')
			check(t, filepath.Join("declarative", a.Name()), files, "")
		})
	}
}

func TestDeclarativeConfigsReadNothing(t *testing.T) {
	empty := t.TempDir()
	t.Setenv("HOME", empty)
	t.Setenv("USERPROFILE", empty)
	want := render(t, declarativeRequest)

	home := t.TempDir()
	const canary = "CANARY-SECRET-4b"
	for rel, body := range map[string]string{
		".claude/settings.json":            `{"env":{"OTEL_EXPORTER_OTLP_HEADERS":"Authorization=Bearer ` + canary + `"}}`,
		".codex/config.toml":               "[otel]\nexporter = { otlp-http = { headers = { Authorization = \"Bearer " + canary + "\" } } }\n",
		".codex/hooks.json":                `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo ` + canary + `"}]}]}}`,
		".grok/config.toml":                "otel_endpoint = \"http://127.0.0.1:43180/" + canary + "\"\n",
		".omp/agent/.env":                  "OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:43180/" + canary + "\n",
		".pi/agent/extensions/terma.ts":    "// " + canary + "\n",
		".gemini/config/hooks.json":        `{"terma":{"Stop":[{"type":"command","command":"echo ` + canary + `"}]}}`,
		".copilot/hooks/terma.json":        `{"version":1,"hooks":{}}`,
		".config/muse/settings.json":       `{"schema_version":1,"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo ` + canary + `"}]}]}}`,
		".zshrc":                           "export TOKEN=" + canary + "\n",
		".config/terma/relay/token":        canary + "\n",
		"elsewhere/claude/settings.json":   `{"env":{"X":"` + canary + `"}}`,
		"elsewhere/pi/extensions/terma.ts": "// " + canary + "\n",
	} {
		p := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "elsewhere", "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "elsewhere", "codex"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, "elsewhere", "pi"))
	t.Setenv("GROK_HOME", filepath.Join(home, "elsewhere", "grok"))
	t.Setenv("COPILOT_HOME", filepath.Join(home, "elsewhere", "copilot"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "elsewhere", "xdg"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "elsewhere", "data"))
	t.Setenv("SHELL", "/bin/fish")
	t.Setenv("TERMA_RELAY_TOKEN", canary)
	got := render(t, declarativeRequest)
	if string(got) != string(want) {
		t.Fatal("the configuration printed in a populated home differs from the one printed in an empty home")
	}
	if strings.Contains(string(got), canary) {
		t.Fatal("a secret from the home reached the printed configuration")
	}
}

func TestDeclarativeTargetsKeepSecretsApart(t *testing.T) {
	secret := map[string][]string{
		"codex":   {"~/.codex/config.toml"},
		"grok":    {"~/.grok/config.toml"},
		"omp":     {"~/.omp/agent/.env"},
		"copilot": {"~/.config/Code/User/settings.json", "~/Library/Application Support/Code/User/settings.json"},
	}
	for _, a := range declaratives(t) {
		c, err := a.DeclarativeConfig(declarativeRequest)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range c.Files {
			moved := filepath.Join(t.TempDir(), "elsewhere", path.Base(f.Target))
			if !agents.DeclarativeTarget(a, moved) {
				t.Errorf("%s: %s is not a declarative target", a.Name(), moved)
			}
		}
		for _, p := range secret[a.Name()] {
			if agents.DeclarativeTarget(a, p) {
				t.Errorf("%s: %s holds the relay's token but reads as declarative", a.Name(), p)
			}
		}
	}
	copilot, _ := builtin.Agents("").Lookup("copilot")
	for _, login := range []string{"~/.bash_profile", "~/.bash_login", "~/.profile"} {
		if !agents.DeclarativeTarget(copilot, login) {
			t.Errorf("copilot: %s, which sources ~/.bashrc, is not a declarative target", login)
		}
	}
	gemini, _ := builtin.Agents("").Lookup("gemini")
	if agents.DeclarativeTarget(gemini, "~/.gemini/settings.json") {
		t.Error("an agent without a printed configuration has a declarative target")
	}
}

func TestPrintedHooksNeedNoChange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the printed configuration is the POSIX one")
	}
	for _, a := range declaratives(t) {
		u, ok := a.(agents.UserHooks)
		if !ok {
			continue
		}
		t.Run(a.Name(), func(t *testing.T) {
			c, err := a.DeclarativeConfig(declarativeRequest)
			if err != nil {
				t.Fatal(err)
			}
			hooksPath, err := u.UserHooksPath()
			if err != nil {
				t.Fatal(err)
			}
			var printed *agents.DeclarativeFile
			for i, f := range c.Files {
				if path.Base(f.Target) == filepath.Base(hooksPath) && strings.Contains(f.Content, " hook --user ") {
					printed = &c.Files[i]
				}
			}
			if printed == nil {
				t.Fatalf("no printed file for %s", hooksPath)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, filepath.Base(hooksPath)), []byte(printed.Content), 0o444); err != nil {
				t.Fatal(err)
			}
			plan, err := u.PlanUserHooks(dir, hookmgr.UserHookCommand(terma), true)
			if err != nil {
				t.Fatal(err)
			}
			if !plan.Empty() {
				t.Errorf("setup would rewrite the printed hooks: %s", plan.Changes[0].After)
			}
		})
	}
}

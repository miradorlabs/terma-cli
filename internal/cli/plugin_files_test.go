package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The agents whose exporter is a whole file of terma's lose it only while it is what terma
// generates: one the developer changed or wrote stays and is named, also with the relay's token.
func TestCleanupDeletesOnlyGeneratedPluginFiles(t *testing.T) {
	for agent, rel := range map[string]string{
		"pi":       ".pi/agent/extensions/terma.ts",
		"opencode": ".config/opencode/plugins/terma.js",
		"omp":      ".omp/agent/extensions/terma-omp.ts",
		"dsh":      ".dsh/plugins/terma-relay.mjs",
		"hermes":   ".hermes/plugins/terma/__init__.py",
	} {
		for kind, edit := range map[string]func(string) string{
			"generated": func(s string) string { return s },
			"edited":    func(s string) string { return s + "\n// mine\n" },
			"edited on the config line": func(s string) string {
				if agent == "hermes" {
					return strings.Replace(s, "  # terma:config", "; mine()  # terma:config", 1)
				}
				at := strings.Index(s, "= {")
				end := at + strings.Index(s[at:], "\n")
				return s[:end] + "; mine()" + s[end:]
			},
			"the developer's own": func(string) string {
				return "// Terma notes of mine\nconst t = \"0123456789abcdef0123456789abcdef0123456789abcdef\"\n"
			},
		} {
			t.Run(agent+" "+kind, func(t *testing.T) {
				home, _, stateDir, _ := setupEnvironment(t)
				t.Setenv("PATH", t.TempDir())
				t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
				if agent == "omp" {
					t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".omp", "agent"))
				}
				releaseVersion(t)
				seedRelayExporters(t, stateDir, agent)
				path := filepath.Join(home, filepath.FromSlash(rel))
				before := readFile(t, path)
				after := edit(before)
				if (after == before) != (kind == "generated") {
					t.Fatalf("the edit changed nothing in\n%s", before)
				}
				writeFile(t, path, after)
				out, err := runTerma(t, "teardown", "--yes")
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				data, _ := os.ReadFile(path)
				if kind == "generated" {
					if data != nil {
						t.Errorf("%s survived:\n%s", rel, out)
					}
					return
				}
				if string(data) != after {
					t.Errorf("%s is %q", rel, data)
				}
				if !strings.Contains(out, "Left ") || !strings.Contains(out, filepath.Base(filepath.Dir(path))) {
					t.Errorf("did not name it:\n%s", out)
				}
				if testApp.hasLeftovers() {
					t.Error("cleanup would run again for what it leaves")
				}
			})
		}
	}
}

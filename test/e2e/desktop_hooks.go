package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func desktopHooks(t *testing.T, agent string, events []string, path, rec string) {
	t.Helper()
	hooks := map[string]any{}
	for _, e := range events {
		cmd, err := HookRecorderCommand(rec, e, hookMatchAll)
		if err != nil {
			t.Fatal(err)
		}
		group := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": cmd, "timeout": 30}}}
		if agent == "claude" {
			group["matcher"] = "*"
		}
		hooks[e] = []any{group}
	}
	var doc map[string]any
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &doc)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	doc["hooks"] = hooks
	data, _ := json.MarshalIndent(doc, "", "  ")
	writeFiles(t, map[string]string{path: string(data) + "\n"})
}

func recordDesktopHooks(t *testing.T, b Binary, events []string, source, rec string, started []string, root, trust string) {
	t.Helper()
	calls := HookCallsIn(rec)
	probe := HooksProbeOf(events, source, calls, started, root)
	probe.Method = 0
	probe.Trust = trust
	probe.NotFired = map[string]string{}
	for _, e := range probe.Supported {
		if s := probe.Events[e]; s == nil {
			probe.NotFired[e] = "the desktop profile runs one first turn, not the hooks probe: the turn did not fire it"
		} else {
			s.Matcher = nil
		}
	}
	t.Logf("%s %s: %d hook runs of %d events", b.Harness, b.Version, len(calls), len(probe.Events))
	RecordProbe(t, b, "hooks", probe)
}

func trustCodexDesktopHooks(t *testing.T, codex, home, cwd string) string {
	t.Helper()
	env := append(os.Environ(), "CODEX_HOME="+home)
	a, err := launchAppServer(t, codex, []string{"app-server"}, cwd, env, "terma-e2e")
	if err != nil {
		t.Fatalf("start the bundled app-server to trust the hooks: %v", err)
	}
	defer a.Close()
	res, err := a.tryCall("hooks/list", map[string]any{"cwds": []string{cwd}})
	if err != nil {
		t.Fatalf("hooks/list: %v", err)
	}
	hashes := map[string]string{}
	for _, h := range listedHooks(res) {
		if h.Status != "" && !h.Managed && !strings.EqualFold(h.Status, "trusted") {
			hashes[h.Key] = h.Hash
		}
	}
	gated := slices.ContainsFunc(listedHooks(res), func(h codexListedHook) bool { return h.Status != "" })
	if len(hashes) > 0 {
		cfg := filepath.Join(home, "config.toml")
		existing, _ := os.ReadFile(cfg)
		if err := os.WriteFile(cfg, []byte(withCodexHookTrust(string(existing), hashes)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if gated {
		return "trusted"
	}
	return ""
}

func writeFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for path, content := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

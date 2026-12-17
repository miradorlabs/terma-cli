package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type Capability struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

var Capabilities = []Capability{
	{"relay.telemetry", "Telemetry reaches the project through the local relay"},
	{"relay.only_opted_in", "Nothing leaves for sessions no repository opted in to"},
	{"relay.content_withheld", "Prompts and tool content withheld when the project says so"},
	{"relay.content_allowed", "Prompts and tool content delivered when allowed"},
	{"relay.equivalent", "The same telemetry through the relay as exported directly"},
	{"relay.cold_start", "Relay not running when the session starts"},
	{"relay.replaced_mid_turn", "Relay replaced by a newer terma mid-turn: the session still arrives whole"},
	{"relay.late_claim", "Session claimed after its first export"},
	{"relay.resumed_elsewhere", "A session resumed outside the repository stays out"},
	{"relay.subagents", "Subagents' work attributed to their session"},
	{"relay.tools_no_token", "Tools the agent runs never inherit the relay's token"},
	{"relay.desktop", "The desktop app through the relay"},
	{"relay.daemon", "The shared background server through the relay"},
	{"global.placement", "Global mode: every session placed in its project"},
	{"global.commits", "Global mode: every commit carries its session"},
	{"global.managed", "Global mode: organization-managed hooks, no trust step"},
	{"relay.heartbeat", "The machine's heartbeat reaches the project's ingest"},
}

var Harnesses = []struct{ ID, Name string }{
	{"claude", "Claude Code"}, {"codex", "Codex CLI"}, {"opencode", "OpenCode"}, {"gemini", "Gemini CLI"},
	{"antigravity", "Antigravity CLI"}, {"omp", "OMP"}, {"grok", "Grok Build"}, {"pi", "Pi"}, {"hermes", "Hermes"},
	{"dsh", "DeepSeek Harness"}, {"t3", "T3 Code"}, {"cursor", "Cursor"}, {"claude-desktop", "Claude Desktop"},
	{"codex-desktop", "Codex Desktop"},
}

type CompatRow struct {
	Harness    string    `json:"harness"`
	Version    string    `json:"version"`
	Capability string    `json:"capability"`
	Result     string    `json:"result"`
	Platform   string    `json:"platform"`
	Test       string    `json:"test"`
	Terma      string    `json:"terma,omitempty"`
	Why        string    `json:"why,omitempty"`
	At         time.Time `json:"at"`
}

var (
	compatMu   sync.Mutex
	compatRows []CompatRow
	scenarios  = map[string]string{}
	skipWhy    = map[string]string{}
	failureWhy = map[string]string{}
)

func scenarioOf(t *testing.T, harness string) {
	skipUnlessSelected(t, harness)
	compatMu.Lock()
	defer compatMu.Unlock()
	scenarios[t.Name()] = harness
}

func harnessOf(t *testing.T) string {
	compatMu.Lock()
	defer compatMu.Unlock()
	for name := t.Name(); ; {
		if h, ok := scenarios[name]; ok {
			return h
		}
		i := strings.LastIndexByte(name, '/')
		if i < 0 {
			return ""
		}
		name = name[:i]
	}
}

func blockChecks(t *testing.T, why string) {
	t.Helper()
	compatMu.Lock()
	skipWhy[t.Name()] = why
	compatMu.Unlock()
}

func SkipBuild(t *testing.T, why string) {
	t.Helper()
	blockChecks(t, why)
	Record(t.Name(), "not run", why)
	t.Skip(why)
}

func checkFailure(t *testing.T, why string) {
	compatMu.Lock()
	defer compatMu.Unlock()
	for name := t.Name(); ; {
		if scenarios[name] != "" {
			if failureWhy[name] == "" {
				failureWhy[name] = why
			}
			return
		}
		i := strings.LastIndexByte(name, '/')
		if i < 0 {
			return
		}
		name = name[:i]
	}
}

func checkResult(failed, skipped bool, blocked string) string {
	switch {
	case blocked != "" || skipped:
		return "not run"
	case failed:
		return "fail"
	}
	return "pass"
}

func Proves(t *testing.T, harness, version, capability string) {
	t.Helper()
	known := false
	for _, c := range Capabilities {
		known = known || c.ID == capability
	}
	if !known {
		t.Fatalf("Proves: unknown capability %q: add it to Capabilities", capability)
	}
	scenarioOf(t, harness)
	t.Cleanup(func() {
		compatMu.Lock()
		defer compatMu.Unlock()
		why := skipWhy[t.Name()]
		result := checkResult(t.Failed(), t.Skipped(), why)
		if result == "fail" {
			why = failureWhy[t.Name()]
		}
		compatRows = append(compatRows, CompatRow{Harness: harness, Version: version, Capability: capability,
			Result: result, Platform: runtime.GOOS + "/" + runtime.GOARCH, Test: t.Name(), Why: why, At: time.Now().UTC()})
	})
}

func ProvesAll(t *testing.T, b Binary, capabilities ...string) {
	t.Helper()
	for _, c := range capabilities {
		Proves(t, b.Harness, b.Version, c)
	}
}

func WriteCompat(dir, terma string) error {
	compatMu.Lock()
	rows := append([]CompatRow(nil), compatRows...)
	compatMu.Unlock()
	merged := map[[4]string]CompatRow{}
	for _, r := range rows {
		r.Terma = terma
		k := [4]string{r.Harness, r.Version, r.Platform, r.Capability}
		prev, seen := merged[k]
		if !seen || rank(r.Result) > rank(prev.Result) || (r.Result == prev.Result && prev.Why == "" && r.Why != "") {
			merged[k] = r
		}
	}
	out := make([]CompatRow, 0, len(merged))
	for _, r := range merged {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Harness != b.Harness {
			return a.Harness < b.Harness
		}
		if a.Version != b.Version {
			return a.Version < b.Version
		}
		return a.Capability < b.Capability
	})
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "compat.json"), append(data, '\n'), 0o644)
}

func rank(result string) int {
	switch result {
	case "fail":
		return 2
	case "pass":
		return 1
	}
	return 0
}

package e2e

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestUpgradeFrom033(t *testing.T) {
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	builds := ClaudeBinaries(t)
	if len(builds) == 0 {
		t.Skip("no Claude Code build to test")
	}
	claude := builds[len(builds)-1]

	t.Run("compatible", func(t *testing.T) {
		sb, legacy, newBuild, pristine := installRelease033(t, claude)
		before := snapshot(sb)
		oldRelay := recordedPID(filepath.Join(sb.TermaConfig, "relay"))
		if oldRelay <= 0 || syscall.Kill(oldRelay, 0) != nil {
			t.Fatalf("terma %s's relay is not running (pid %d)", releasedTerma, oldRelay)
		}
		sb.Receiver.Reset()
		installTerma(t, newBuild, sb.Terma)
		if out := sb.doctor(); !strings.Contains(out, "a previous terma's files are still here") {
			t.Errorf("doctor does not flag terma %s's files before setup:\n%s", releasedTerma, out)
		}
		if _, out, err := upgradeSetup(sb); err != nil {
			t.Fatalf("terma setup over %s: %v\n%s", releasedTerma, err, out)
		}
		sb.Receiver.Down(false)
		if syscall.Kill(oldRelay, 0) == nil {
			t.Errorf("terma %s's relay (pid %d) still runs after setup", releasedTerma, oldRelay)
		}
		if legacy.cliRevokes.Load() == 0 {
			t.Errorf("setup did not revoke terma %s's sign-in", releasedTerma)
		}
		checkOnlyNewState(t, sb, before)
		checkTermaHooks(t, sb, true)
		if out := sb.doctor(); len(doctorProblems(out, sb.Dir)) > 0 {
			t.Errorf("doctor is not clean after the upgrade: %v\n%s", doctorProblems(out, sb.Dir), out)
		}

		_, sid := sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
		if !waitFor(30*time.Second, func() bool { return reached(sb.Receiver)[sid]["header "+sb.ProjectID] }) {
			t.Errorf("the session after the upgrade never reached project %s: %v", sb.ProjectID, reached(sb.Receiver)[sid])
		}
		if sent := sentForTeams(sb.Receiver); len(sent) > 0 {
			t.Errorf("terma %s's queued data or team routes were sent after the upgrade: %v", releasedTerma, sent)
		}

		sb.StopRelay()
		sb.terma(sb.Repo, "teardown", "--yes", "--sign-out")
		checkTermaHooks(t, sb, false)
		gone := snapshot(sb)
		for _, f := range agentSettings(sb) {
			if gone[f] != pristine[f] {
				t.Errorf("teardown did not restore %s:\n%s\nwant:\n%s", f, gone[f], pristine[f])
			}
		}
		for _, p := range sortedKeys(gone) {
			if rel, ok := strings.CutPrefix(p, sb.TermaConfig+string(filepath.Separator)); ok && !slices.Contains(keptByTeardown, rel) {
				t.Errorf("teardown left %s behind", rel)
			}
		}
	})

	t.Run("incompatible", func(t *testing.T) {
		sb, legacy, newBuild, _ := installRelease033(t, claude)
		sb.StopRelay()
		before := settledSnapshot(t, sb)
		legacy.incompatible.Store(true)
		installTerma(t, newBuild, sb.Terma)
		_, out, err := upgradeSetup(sb)
		if err == nil || !strings.Contains(out, "Nothing was set up.") || !strings.Contains(out, "previous terma's setup on this machine was left as it was") {
			t.Fatalf("setup = %v, want the refusal that says terma %s's setup was left as it was:\n%s", err, releasedTerma, out)
		}
		after := snapshot(sb)
		for _, p := range sortedKeys(after) {
			if _, ok := before[p]; !ok {
				t.Errorf("a refused setup wrote %s", p)
			}
		}
		for _, p := range sortedKeys(before) {
			if v, ok := after[p]; !ok || v != before[p] {
				t.Errorf("a refused setup changed or removed %s", p)
			}
		}
		if n := legacy.cliRevokes.Load(); n != 0 {
			t.Errorf("a refused setup revoked terma %s's sign-in %d times", releasedTerma, n)
		}

		release, err := ensureReleasedTerma(releasedTerma)
		if err != nil {
			t.Fatal(err)
		}
		installTerma(t, release, sb.Terma)
		sb.Receiver.Down(false)
		_, sid := sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
		if !waitFor(30*time.Second, func() bool { return reached(sb.Receiver)[sid]["key Bearer "+secretLike(serverKeyPrefix, 1)] }) {
			t.Errorf("terma %s no longer records after the refused setup: %v", releasedTerma, reached(sb.Receiver)[sid])
		}
	})
}

var keptByTeardown = []string{"installation-id", "installation-id.lock", "config.json", "config.json.lock",
	"user-credentials.json", "user-credentials.json.lock", "relay-lane.json", "keys.json", "keys.json.lock"}

var plainStateDirs = []string{"spool", "policies", "routing", "pushes", "history", filepath.Join("relay", "outbox"), filepath.Join("relay", "claims")}

func installRelease033(t *testing.T, claude Binary) (sb *Sandbox, legacy *release033Account, newBuild string, pristine map[string]string) {
	t.Helper()
	release, err := ensureReleasedTerma(releasedTerma)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
	sb = New(t, Isolated, WithClaude(claude), WithProject(desktopProject), BeforeSetup())
	_ = os.Remove(filepath.Join(sb.Dir, "path", "terma"))
	pristine = snapshot(sb)
	sb.ExtraEnv = append(sb.ExtraEnv, "TERMA_NO_UPDATE_CHECK=1")
	newBuild = sb.Terma
	sb.Terma = filepath.Join(sb.Dir, "install", "terma")
	installTerma(t, release, sb.Terma)
	sb.terma(sb.Repo, "config", "set", "--otlp-url", sb.Receiver.URL())
	legacy = newRelease033Account(sb)
	sb.startAccountServer(legacy.serve)
	if _, out, err := sb.grantSetup(accountUser, teamOrg, legacy.delegate, "--org", teamOrg, "--team", teamProject, "--harness", setupHarnesses); err != nil {
		t.Fatalf("terma %s setup: %v\n%s", releasedTerma, err, out)
	}
	sb.Receiver.Down(true)
	var calls atomic.Int32
	provider := httptest.NewServer(claudeTelemetryProvider(&calls))
	t.Cleanup(provider.Close)
	sb.ClaudeBaseURL = provider.URL
	sb.relayed = true
	sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
	queued := filepath.Join(sb.TermaConfig, "spool", "events.jsonl")
	if !waitFor(10*time.Second, func() bool { info, err := os.Stat(queued); return err == nil && info.Size() > 0 }) {
		t.Fatalf("terma %s queued nothing while the backend was down", releasedTerma)
	}
	return sb, legacy, newBuild, pristine
}

func upgradeSetup(sb *Sandbox) (map[string]any, string, error) {
	return sb.grantSetup(accountUser, accountOrg, func(request map[string]any) string {
		challenge, _ := request["challenge"].(string)
		code, err := sb.account.Delegate(challenge, "Terma Desktop")
		if err != nil {
			sb.T.Fatal(err)
		}
		return code
	}, "--org", accountOrg, "--project", sb.ProjectID, "--harness", setupHarnesses)
}

func checkOnlyNewState(t *testing.T, sb *Sandbox, before map[string]string) {
	t.Helper()
	after := snapshot(sb)
	if marker := after[filepath.Join(sb.TermaConfig, "format")]; marker != "1\n" {
		t.Errorf("setup left the format marker as %q, want %q", marker, "1\n")
	}
	for _, p := range sortedKeys(before) {
		rel, _ := strings.CutPrefix(p, sb.TermaConfig+string(filepath.Separator))
		_, kept := after[p]
		if kept && slices.ContainsFunc(plainStateDirs, func(dir string) bool { return strings.HasPrefix(rel, dir+string(filepath.Separator)) }) {
			t.Errorf("terma %s's %s is still there", releasedTerma, rel)
		}
	}
	for _, p := range sortedKeys(after) {
		if strings.HasSuffix(p, ".log") {
			continue
		}
		for _, id := range []string{teamOrg, teamProject, teamNeighbour, cliAccessPrefix, cliRefreshPrefix, serverKeyPrefix} {
			if strings.Contains(after[p], id) {
				t.Errorf("%s still holds terma %s's %s:\n%s", p, releasedTerma, id, tail(after[p], 600))
			}
		}
		if strings.HasPrefix(p, sb.TermaConfig) && strings.Contains(after[p], `"team`) {
			t.Errorf("%s is still in terma %s's format:\n%s", p, releasedTerma, tail(after[p], 400))
		}
	}
}

func checkTermaHooks(t *testing.T, sb *Sandbox, want bool) {
	t.Helper()
	for _, f := range []string{filepath.Join(sb.ClaudeConfig, "settings.json"), filepath.Join(sb.CodexHome, "hooks.json")} {
		data, err := os.ReadFile(f)
		if err != nil && !(os.IsNotExist(err) && !want) {
			t.Errorf("%s: %v", f, err)
			continue
		}
		var doc struct {
			Hooks map[string]any `json:"hooks"`
		}
		_ = json.Unmarshal(data, &doc)
		total := 0
		for event, entries := range doc.Hooks {
			n := 0
			for _, c := range hookCommands(entries) {
				if strings.Contains(c, sb.Terma) {
					n++
				}
			}
			if n > 1 {
				t.Errorf("%s runs terma %d times on %s:\n%s", f, n, event, data)
			}
			total += n
		}
		if want != (total > 0) {
			t.Errorf("%s has %d of terma's hooks, want them %s:\n%s", f, total, map[bool]string{true: "there", false: "gone"}[want], data)
		}
	}
}

func hookCommands(v any) []string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if s, ok := x.(string); ok && k == "command" {
				out = append(out, s)
			} else {
				out = append(out, hookCommands(x)...)
			}
		}
	case []any:
		for _, x := range v {
			out = append(out, hookCommands(x)...)
		}
	}
	return out
}

func sentForTeams(r *Receiver) []string {
	var out []string
	for _, req := range r.Requests() {
		if req.Project == teamProject || req.Project == teamNeighbour || strings.Contains(req.Authorization, serverKeyPrefix) {
			out = append(out, fmt.Sprintf("%s %q %q %v", req.Path, req.Project, req.Authorization, req.Payload))
		}
	}
	return out
}

func settledSnapshot(t *testing.T, sb *Sandbox) map[string]string {
	t.Helper()
	prev := snapshot(sb)
	for range 20 {
		time.Sleep(time.Second)
		next := snapshot(sb)
		if reflect.DeepEqual(prev, next) {
			return next
		}
		prev = next
	}
	t.Fatalf("terma %s's files never settled", releasedTerma)
	return nil
}

func waitFor(timeout time.Duration, ok func() bool) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

func installTerma(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to+".tmp", data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(to+".tmp", to); err != nil {
		t.Fatal(err)
	}
}

func snapshot(sb *Sandbox) map[string]string {
	out := map[string]string{}
	for _, root := range []string{sb.TermaConfig, sb.Home, sb.ClaudeConfig, sb.CodexHome} {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if data, err := os.ReadFile(p); err == nil {
				out[p] = string(data)
			}
			return nil
		})
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func agentSettings(sb *Sandbox) []string {
	return []string{filepath.Join(sb.ClaudeConfig, "settings.json"), filepath.Join(sb.CodexHome, "config.toml"), filepath.Join(sb.CodexHome, "hooks.json")}
}

func doctorProblems(out, sandbox string) []string {
	var bad []string
	checks := false
	for line := range strings.Lines(out) {
		l := strings.TrimSpace(line)
		switch {
		case l == "Checks":
			checks = true
		case l == "" || !checks:
		case !strings.HasPrefix(l, "! ") && !strings.HasPrefix(l, "✗ "):
		default:
			if _, other, ok := strings.Cut(l, "a different build is also installed: "); ok && !strings.HasPrefix(other, sandbox) {
				continue
			}
			bad = append(bad, l)
		}
		if strings.HasPrefix(l, "Setup needs attention") {
			break
		}
	}
	return bad
}

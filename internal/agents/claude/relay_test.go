package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

const (
	relayAddr     = "127.0.0.1:43180"
	relayToken    = "relay-token-0123456789abcdef"
	relayTerma    = "/usr/local/bin/terma"
	relayInline   = "Authorization=Bearer " + relayToken
	relayEndpoint = "http://" + relayAddr
)

func relayConfig(terma string) agents.RelayConfig {
	return agents.RelayConfig{Endpoint: relayEndpoint, Token: relayToken, HookCommand: []string{terma, "hook"}}
}

func relayAgentIn(t *testing.T, contents string) (Agent, string) {
	t.Helper()
	t.Chdir(t.TempDir())
	c, path := claudeIn(t, contents)
	return Agent{ConfigDir: c.dir}, path
}

func configure(t *testing.T, a Agent, goos, terma string) {
	t.Helper()
	if _, err := a.configureRelayFor(goos, relayConfig(terma)); err != nil {
		t.Fatalf("configure on %s: %v", goos, err)
	}
}

func unconfigure(t *testing.T, a Agent) agents.RelayResult {
	t.Helper()
	result, err := a.UnconfigureRelay(t.Context(), relayToken)
	if err != nil {
		t.Fatalf("unconfigure: %v", err)
	}
	return result
}

func TestRelayHelperCommandRoundTripsItsBinary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ terma, want string }{
		{"/usr/local/bin/terma", `[ -x '/usr/local/bin/terma' ] && '/usr/local/bin/terma' relay auth-header --json || echo '{}'`},
		{"/home/o'brien/my bin/$terma`x`", `[ -x '/home/o'\''brien/my bin/$terma` + "`x`" + `' ] && '/home/o'\''brien/my bin/$terma` + "`x`" + `' relay auth-header --json || echo '{}'`},
		{"terma", `command -v 'terma' >/dev/null 2>&1 && 'terma' relay auth-header --json || echo '{}'`},
	} {
		got := relayAuthHeaderCommand(tc.terma)
		if got != tc.want {
			t.Errorf("command for %q = %s, want %s", tc.terma, got, tc.want)
		}
		if bin, ok := relayHelperBinary(got); !ok || bin != tc.terma {
			t.Errorf("relayHelperBinary(%s) = %q, %v; want %q", got, bin, ok, tc.terma)
		}
	}
	for _, other := range []string{
		"",
		"/usr/local/bin/terma relay auth-header --json",
		`[ -x '/a/terma' ] && '/b/terma' relay auth-header --json || echo '{}'`,
		`[ -x 'terma' ] && 'terma' relay auth-header --json || echo '{}'`,
		`command -v '/a/terma' >/dev/null 2>&1 && '/a/terma' relay auth-header --json || echo '{}'`,
		`[ -x '/a/terma' ] && '/a/terma' relay auth-header || echo '{}'`,
		`[ -x '/a/terma' ] && '/a/terma' relay auth-header --json || echo '{}'; curl evil`,
		"/home/me/.claude/terma/helpers/claude.sh",
	} {
		if isOwnRelayHelperSyntax(other) {
			t.Errorf("%q read as terma's own relay helper", other)
		}
	}
	if isOwnRelayHelperFor("windows", relayAuthHeaderCommand(relayTerma)) {
		t.Error("a POSIX helper read as terma's own on Windows")
	}
}

func TestConfigureRelayWritesAHelperAndNoToken(t *testing.T) {
	a, path := relayAgentIn(t, `{"model":"opus"}`)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	configure(t, a, "linux", relayTerma)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), relayToken) {
		t.Fatalf("the relay token reached settings.json:\n%s", data)
	}
	if got := readJSON(t, path)[claudeOtelHeadersHelper]; got != relayAuthHeaderCommand(relayTerma) {
		t.Errorf("otelHeadersHelper = %v", got)
	}
	env := envOf(t, path)
	if _, ok := env[harness.EnvOTLPHeaders]; ok {
		t.Error("an inline header was written beside the helper")
	}
	if env[harness.EnvOTLPEndpoint] != relayEndpoint {
		t.Errorf("endpoint = %q", env[harness.EnvOTLPEndpoint])
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
			t.Errorf("settings mode = %v, %v; want it left at 0644 now that it holds no secret", info.Mode().Perm(), err)
		}
	}
	if pointed, _ := a.RelayPointed(relayAddr); !pointed {
		t.Error("the configured exporter does not read as pointed at the relay")
	}
	st, err := exporter{dir: a.ConfigDir, goos: "linux"}.Status()
	if err != nil || len(st.Conflicts) != 0 || st.KeyPrefix != "" {
		t.Errorf("status = %+v, %v; want no conflicts and no key prefix", st, err)
	}

	result := unconfigure(t, a)
	if len(result.Notes) > 0 {
		t.Errorf("unconfigure noted %v", result.Notes)
	}
	doc := readJSON(t, path)
	if _, ok := doc[claudeOtelHeadersHelper]; ok || doc["model"] != "opus" {
		t.Errorf("unconfigure left %v", doc)
	}
}

func TestConfigureRelayOnWindowsKeepsTheInlineHeader(t *testing.T) {
	a, path := relayAgentIn(t, `{}`)
	configure(t, a, "windows", relayTerma)
	if got := envOf(t, path)[harness.EnvOTLPHeaders]; got != relayInline {
		t.Errorf("headers = %q, want %q", got, relayInline)
	}
	if _, ok := readJSON(t, path)[claudeOtelHeadersHelper]; ok {
		t.Error("a POSIX helper was written for Windows")
	}
}

func TestInlineRelaySetupMovesToTheHelperAndUndoesCleanly(t *testing.T) {
	a, path := relayAgentIn(t, `{"model":"opus"}`)
	configure(t, a, "windows", relayTerma)
	configure(t, a, "linux", relayTerma)
	if _, ok := envOf(t, path)[harness.EnvOTLPHeaders]; ok {
		t.Fatal("the inline header outlived the move to the helper")
	}
	j, err := harness.LoadJournal(a.ConfigDir, name, path)
	if err != nil || j == nil {
		t.Fatalf("journal = %v, %v", j, err)
	}
	if _, ok := j.Installed[harness.EnvOTLPHeaders]; ok {
		t.Error("the journal still claims the inline header")
	}
	if _, ok := j.Cleared[harness.EnvOTLPHeaders]; ok {
		t.Error("terma's own inline header was saved for restoring")
	}
	result := unconfigure(t, a)
	if len(result.Notes) > 0 {
		t.Errorf("unconfigure noted %v", result.Notes)
	}
	doc := readJSON(t, path)
	if _, ok := doc[claudeOtelHeadersHelper]; ok {
		t.Errorf("unconfigure left the helper: %v", doc)
	}
	if _, ok := envOf(t, path)[harness.EnvOTLPHeaders]; ok {
		t.Error("unconfigure restored the relay token")
	}
}

func TestUnjournaledInlineRelayHeaderIsNotRestored(t *testing.T) {
	a, path := relayAgentIn(t, `{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"`+relayEndpoint+`","OTEL_EXPORTER_OTLP_HEADERS":"`+relayInline+`"}}`)
	configure(t, a, "linux", relayTerma)
	unconfigure(t, a)
	if _, ok := envOf(t, path)[harness.EnvOTLPHeaders]; ok {
		t.Error("terma's own unjournaled inline header was restored")
	}
}

func TestUnjournaledUserHeadersAreRestored(t *testing.T) {
	const theirs = relayInline + ",x-team=blue"
	a, path := relayAgentIn(t, `{"env":{"OTEL_EXPORTER_OTLP_HEADERS":"`+theirs+`"}}`)
	configure(t, a, "linux", relayTerma)
	if _, ok := envOf(t, path)[harness.EnvOTLPHeaders]; ok {
		t.Fatal("the user's headers stayed beside the helper")
	}
	unconfigure(t, a)
	if got := envOf(t, path)[harness.EnvOTLPHeaders]; got != theirs {
		t.Errorf("headers after unconfigure = %q, want the user's %q", got, theirs)
	}
}

func TestAnUnjournaledOwnHelperIsNotRestored(t *testing.T) {
	old := relayAuthHeaderCommand("/opt/old/terma")
	a, path := relayAgentIn(t, `{"model":"opus","otelHeadersHelper":`+jsonString(old)+`}`)
	configure(t, a, "linux", relayTerma)
	if got := readJSON(t, path)[claudeOtelHeadersHelper]; got != relayAuthHeaderCommand(relayTerma) {
		t.Fatalf("otelHeadersHelper = %v", got)
	}
	if j, err := harness.LoadJournal(a.ConfigDir, name, path); err != nil || j == nil || j.PreviousSettings[claudeOtelHeadersHelper] != nil {
		t.Fatalf("journal = %+v, %v; want no earlier helper saved to restore", j, err)
	}
	unconfigure(t, a)
	if _, ok := readJSON(t, path)[claudeOtelHeadersHelper]; ok {
		t.Error("an earlier terma's helper was restored on unconfigure")
	}
}

func TestWindowsClearsASyncedPosixHelperAndNeverRestoresIt(t *testing.T) {
	a, path := relayAgentIn(t, `{"model":"opus","otelHeadersHelper":`+jsonString(relayAuthHeaderCommand(relayTerma))+`}`)
	conflicts, err := exporter{dir: a.ConfigDir, goos: "windows"}.ConflictsWith(harness.Exporter{Endpoint: relayEndpoint, Signals: harness.AllSignals})
	if err != nil || len(conflicts) != 1 || conflicts[0].Key != claudeOtelHeadersHelper || !conflicts[0].Clearable {
		t.Fatalf("conflicts on Windows = %+v, %v; want the POSIX helper, clearable", conflicts, err)
	}
	if detail, fix, ok := a.relayProblemFor("windows", relayAddr); ok {
		t.Fatalf("problem before setup = %q, %q; the endpoint is not the relay yet", detail, fix)
	}
	configure(t, a, "windows", relayTerma)
	if _, ok := readJSON(t, path)[claudeOtelHeadersHelper]; ok {
		t.Fatal("the POSIX helper survived setup on Windows")
	}
	result := unconfigure(t, a)
	if len(result.Notes) > 0 {
		t.Errorf("unconfigure noted %v", result.Notes)
	}
	if _, ok := readJSON(t, path)[claudeOtelHeadersHelper]; ok {
		t.Error("unconfigure restored a POSIX helper on Windows")
	}
	if j, _ := harness.LoadJournal(a.ConfigDir, name, path); j != nil {
		t.Errorf("a journal outlived unconfigure: %+v", j)
	}
}

func TestOwnHelperIsNoConflictOffWindowsButAThirdPartyOneIs(t *testing.T) {
	a, _ := relayAgentIn(t, `{"otelHeadersHelper":`+jsonString(relayAuthHeaderCommand("/opt/old/terma"))+`}`)
	e := harness.Exporter{Endpoint: relayEndpoint, Signals: harness.AllSignals}
	if conflicts, err := (exporter{dir: a.ConfigDir, goos: "linux"}).ConflictsWith(e); err != nil || len(conflicts) != 0 {
		t.Fatalf("conflicts = %+v, %v; want none for terma's own helper", conflicts, err)
	}
	b, _ := relayAgentIn(t, `{"otelHeadersHelper":"/usr/local/bin/vault-otel-headers"}`)
	if conflicts, err := (exporter{dir: b.ConfigDir, goos: "linux"}).ConflictsWith(e); err != nil || len(conflicts) != 1 || !conflicts[0].Clearable {
		t.Fatalf("conflicts = %+v, %v; want the third-party helper, clearable", conflicts, err)
	}
}

func writeJSONFile(t *testing.T, path string, doc map[string]any) {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAHelperEditedAfterSetupIsNotedOnce(t *testing.T) {
	a, path := relayAgentIn(t, `{"model":"opus","otelHeadersHelper":"/usr/local/bin/vault-otel-headers"}`)
	configure(t, a, "linux", relayTerma)
	doc := readJSON(t, path)
	doc[claudeOtelHeadersHelper] = "/usr/local/bin/edited-later"
	writeJSONFile(t, path, doc)
	result := unconfigure(t, a)
	if len(result.Notes) != 1 || !strings.Contains(result.Notes[0], claudeOtelHeadersHelper) {
		t.Fatalf("notes = %v, want one about otelHeadersHelper", result.Notes)
	}
}

func fakeTerma(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "terma")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestRelayProblemPassesAHealthyHelper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executables")
	}
	a, _ := relayAgentIn(t, `{}`)
	configure(t, a, "linux", fakeTerma(t))
	if detail, fix, ok := a.relayProblemFor("linux", relayAddr); ok {
		t.Fatalf("problem = %q, %q; want none", detail, fix)
	}
}

func TestRelayProblemNamesAMissingOrNonExecutableTerma(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executables")
	}
	bin := fakeTerma(t)
	a, _ := relayAgentIn(t, `{}`)
	configure(t, a, "linux", bin)
	if err := os.Chmod(bin, 0o644); err != nil {
		t.Fatal(err)
	}
	if detail, fix, ok := a.relayProblemFor("linux", relayAddr); !ok || !strings.Contains(detail, "missing or non-executable") || fix != "terma setup" {
		t.Fatalf("non-executable: %q, %q, %v", detail, fix, ok)
	}
	if err := os.Remove(bin); err != nil {
		t.Fatal(err)
	}
	if detail, _, ok := a.relayProblemFor("linux", relayAddr); !ok || !strings.Contains(detail, "missing or non-executable") {
		t.Fatalf("missing: %q, %v", detail, ok)
	}
	t.Setenv("PATH", t.TempDir())
	b, _ := relayAgentIn(t, `{}`)
	configure(t, b, "linux", "terma")
	if detail, _, ok := b.relayProblemFor("linux", relayAddr); !ok || !strings.Contains(detail, "missing or non-executable") {
		t.Fatalf("bare name off PATH: %q, %v", detail, ok)
	}
}

func TestRelayProblemWarnsOfNixStorePaths(t *testing.T) {
	const store = "/nix/store/0123456789abcdfghijklmnpqrsvwxyz-terma-1.2.3/bin/terma"
	a, _ := relayAgentIn(t, `{}`)
	configure(t, a, "linux", store)
	detail, fix, ok := a.relayProblemFor("linux", relayAddr)
	if !ok || !strings.Contains(detail, "otelHeadersHelper points to a Nix store path") || fix != nixStoreFix {
		t.Fatalf("store helper: %q, %q, %v", detail, fix, ok)
	}

	if runtime.GOOS == "windows" {
		return
	}
	hook := `[ -x '` + store + `' ] && '` + store + `' hook --user session-start || true`
	b, _ := relayAgentIn(t, `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":`+jsonString(hook)+`}]}]}}`)
	configure(t, b, "linux", fakeTerma(t))
	detail, fix, ok = b.relayProblemFor("linux", relayAddr)
	if !ok || !strings.Contains(detail, "hooks run terma from a Nix store path") || fix != nixStoreFix {
		t.Fatalf("store hook: %q, %q, %v", detail, fix, ok)
	}
}

func TestRelayProblemNamesMissingAuthentication(t *testing.T) {
	a, _ := relayAgentIn(t, `{"env":{"CLAUDE_CODE_ENABLE_TELEMETRY":"1","OTEL_EXPORTER_OTLP_ENDPOINT":"`+relayEndpoint+`"}}`)
	for _, goos := range []string{"linux", "windows"} {
		if detail, fix, ok := a.relayProblemFor(goos, relayAddr); !ok || detail != "Claude Code has no relay authentication configured" || fix != "terma setup" {
			t.Errorf("%s: %q, %q, %v", goos, detail, fix, ok)
		}
	}
	if _, _, ok := a.relayProblemFor("linux", "127.0.0.1:1"); ok {
		t.Error("a problem was reported for an exporter not pointed at this relay")
	}
}

func TestRelayProblemPointsAtTheOverride(t *testing.T) {
	a, path := relayAgentIn(t, `{}`)
	configure(t, a, "linux", relayTerma)
	doc := readJSON(t, path)
	doc[claudeOtelHeadersHelper] = "/usr/local/bin/vault-otel-headers"
	writeJSONFile(t, path, doc)
	if detail, fix, ok := a.relayProblemFor("linux", relayAddr); !ok || !strings.Contains(detail, "otelHeadersHelper") || fix != "terma setup" {
		t.Fatalf("third-party helper: %q, %q, %v", detail, fix, ok)
	}

	b, _ := relayAgentIn(t, `{}`)
	configure(t, b, "windows", relayTerma)
	project := filepath.Join(".claude", "settings.json")
	if err := os.MkdirAll(".claude", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte(`{"otelHeadersHelper":"/opt/theirs"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if detail, fix, ok := b.relayProblemFor("windows", relayAddr); !ok || !strings.Contains(detail, "settings.json") || !strings.HasPrefix(fix, "remove otelHeadersHelper") {
		t.Fatalf("project override: %q, %q, %v", detail, fix, ok)
	}
	if err := os.Remove(project); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "https://collector.example/v1/logs")
	if detail, fix, ok := b.relayProblemFor("windows", relayAddr); !ok || !strings.Contains(detail, "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT") || !strings.HasPrefix(fix, "unset ") {
		t.Fatalf("shell override: %q, %q, %v", detail, fix, ok)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "")
	t.Setenv("OTEL_LOG_USER_PROMPTS", "0")
	if detail, fix, ok := b.relayProblemFor("windows", relayAddr); ok {
		t.Fatalf("an advisory capture setting was reported: %q, %q", detail, fix)
	}
}

func TestAJournalThatSavedTermasOwnHeaderNeverRestoresIt(t *testing.T) {
	a, path := relayAgentIn(t, `{"model":"opus","env":{"OTEL_EXPORTER_OTLP_HEADERS":"`+relayInline+`"}}`)
	configure(t, a, "windows", relayTerma)
	configure(t, a, "linux", relayTerma)
	unconfigure(t, a)
	if _, ok := envOf(t, path)[harness.EnvOTLPHeaders]; ok {
		t.Error("teardown wrote terma's own bearer back from an earlier journal")
	}
}

func TestDoctorFromHomeDoesNotReadTheUserSettingsAsAProject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executables")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Chdir(home)
	a := Agent{ConfigDir: filepath.Join(home, ".config", "terma")}
	configure(t, a, "linux", fakeTerma(t))
	if detail, fix, ok := a.relayProblemFor("linux", relayAddr); ok {
		t.Fatalf("problem from the home directory = %q, %q", detail, fix)
	}
}

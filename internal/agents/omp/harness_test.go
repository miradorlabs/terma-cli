package omp

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

const relayToken = "relay-token-0123456789abcdef"

func ompIn(t *testing.T) (Agent, string) {
	t.Helper()
	ompOnPath(t, "19.1.0")
	dir := t.TempDir()
	t.Setenv(envAgentDir, filepath.Join(dir, "agent"))
	for _, k := range []string{harness.EnvOTLPEndpoint, harness.EnvOTLPProtocol, ompCaptureContentEnv,
		signalKey(harness.SignalTraces, "ENDPOINT"), signalKey(harness.SignalLogs, "ENDPOINT"), signalKey(harness.SignalMetrics, "ENDPOINT")} {
		t.Setenv(k, "")
	}
	return Agent{ConfigDir: filepath.Join(dir, "terma")}, filepath.Join(dir, "agent", ".env")
}

var testTerma = func() string {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	return exe
}()

func relayConfig() agents.RelayConfig {
	return agents.RelayConfig{Endpoint: "http://127.0.0.1:43180", Token: relayToken, HookCommand: []string{testTerma, "hook"}}
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRelayEnvSpliceAndTeardown(t *testing.T) {
	a, env := ompIn(t)
	const before = `# my omp settings
ANTHROPIC_BASE_URL=https://proxy.example
export OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example:4318 # company collector
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT="https://traces.example/v1/traces"
OTEL_EXPORTER_OTLP_TRACES_HEADERS=x-team=blue
OTEL_METRICS_EXPORTER=none
NOTE="two
lines"
OTEL_EXPORTER_OTLP_ENDPOINT=https://later.example
`
	write(t, env, before, 0o644)

	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	after := read(t, env)
	for _, keep := range []string{"# my omp settings", "ANTHROPIC_BASE_URL=https://proxy.example", "NOTE=\"two\nlines\""} {
		if !strings.Contains(after, keep) {
			t.Errorf("the developer's line %q is gone:\n%s", keep, after)
		}
	}
	f, err := loadEnvFile(env)
	if err != nil {
		t.Fatal(err)
	}
	values := f.values()
	for key, want := range map[string]string{
		harness.EnvOTLPEndpoint:                      "http://127.0.0.1:43180/" + relayToken,
		harness.EnvOTLPProtocol:                      harness.ProtocolHTTPProtobuf,
		signalKey(harness.SignalTraces, "ENDPOINT"):  "http://127.0.0.1:43180/" + relayToken + "/v1/traces",
		signalKey(harness.SignalLogs, "ENDPOINT"):    "http://127.0.0.1:43180/" + relayToken + "/v1/logs",
		signalKey(harness.SignalMetrics, "ENDPOINT"): "http://127.0.0.1:43180/" + relayToken + "/v1/metrics",
		signalKey(harness.SignalTraces, "HEADERS"):   "x-team=blue",
		signalExporterKey(harness.SignalMetrics):     "otlp",
		"NOTE":                                       "two\nlines",
		"ANTHROPIC_BASE_URL":                         "https://proxy.example",
	} {
		if values[key] != want {
			t.Errorf("%s = %q, want %q", key, values[key], want)
		}
	}
	if _, ok := values[ompCaptureContentEnv]; ok {
		t.Errorf("setup wrote %s into the .env", ompCaptureContentEnv)
	}
	if strings.Contains(strings.ToLower(after), "authorization") || strings.Count(after, relayToken) != 4 {
		t.Errorf("the token is somewhere other than the four endpoints:\n%s", after)
	}
	if n := strings.Count(after, harness.EnvOTLPEndpoint+"="); n != 1 {
		t.Errorf("the common endpoint is in the file %d times, want once:\n%s", n, after)
	}
	if !strings.HasPrefix(after, "# my omp settings\nANTHROPIC_BASE_URL=https://proxy.example\nOTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:43180/"+relayToken+"\n") {
		t.Errorf("terma's endpoint did not take the developer's line's place:\n%s", after)
	}
	if info, _ := os.Stat(env); info.Mode().Perm() != 0o600 {
		t.Errorf(".env is %v: it holds the relay's token", info.Mode().Perm())
	}
	if pointed, known := a.RelayPointed("127.0.0.1:43180"); !known || !pointed {
		t.Error("the .env it just wrote does not read as pointed at the relay")
	}

	if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
		t.Fatal(err)
	}
	restored, err := loadEnvFile(env)
	if err != nil {
		t.Fatal(err)
	}
	got := restored.values()
	for key, want := range map[string]string{
		harness.EnvOTLPEndpoint:                     "https://later.example",
		signalKey(harness.SignalTraces, "ENDPOINT"): "https://traces.example/v1/traces",
		signalKey(harness.SignalTraces, "HEADERS"):  "x-team=blue",
		signalExporterKey(harness.SignalMetrics):    "none",
		"NOTE":                                      "two\nlines",
	} {
		if got[key] != want {
			t.Errorf("after teardown %s = %q, want %q", key, got[key], want)
		}
	}
	for _, gone := range []string{harness.EnvOTLPProtocol, harness.EnvOTLPHeaders, ompCaptureContentEnv, signalKey(harness.SignalLogs, "ENDPOINT")} {
		if _, ok := got[gone]; ok {
			t.Errorf("teardown left %s, which the developer never set", gone)
		}
	}
	if strings.Contains(read(t, env), relayToken) {
		t.Error("teardown left the relay's token in the .env")
	}
	if j, err := harness.LoadJournal(a.ConfigDir, name, env); err != nil || j != nil {
		t.Errorf("the journal outlived the teardown: %+v, %v", j, err)
	}
}

func TestRelayEnvReconnectAndRemoval(t *testing.T) {
	a, env := ompIn(t)
	write(t, env, "OTEL_EXPORTER_OTLP_PROTOCOL=grpc\n", 0o600)
	for range 2 {
		if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
		t.Fatal(err)
	}
	if got := read(t, env); got != "OTEL_EXPORTER_OTLP_PROTOCOL=grpc\n" {
		t.Fatalf("after two setups and a teardown the .env is:\n%s", got)
	}

	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(env); !os.IsNotExist(err) {
		t.Fatalf("the .env setup created outlived the teardown: %v", err)
	}
}

func TestRelayEnvTeardownRestoresTheFile(t *testing.T) {
	for name, before := range map[string]string{"empty": "", "blank": "\n  \n", "the developer's": "# mine\nANTHROPIC_BASE_URL=https://proxy.example\n"} {
		t.Run(name, func(t *testing.T) {
			a, env := ompIn(t)
			write(t, env, before, 0o644)
			for range 2 {
				if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
					t.Fatal(err)
				}
			}
			if info, _ := os.Stat(env); info.Mode().Perm() != 0o600 {
				t.Errorf("after setup .env is %v: it holds the relay's token", info.Mode().Perm())
			}
			if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(env)
			if err != nil {
				t.Fatalf("teardown removed the developer's .env: %v", err)
			}
			if info.Mode().Perm() != 0o644 {
				t.Errorf("after teardown .env is %v, want 0644 as it was", info.Mode().Perm())
			}
			if got := read(t, env); got != before {
				t.Errorf("after teardown .env is %q, want %q", got, before)
			}
		})
	}
}

func TestRelayEnvPartialTeardownKeepsTheFilePrivate(t *testing.T) {
	a, env := ompIn(t)
	write(t, env, "A=1\n", 0o644)
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	write(t, env, read(t, env)+harness.EnvOTLPEndpoint+"=https://mine\n", 0o600)
	if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, env), relayToken) {
		t.Fatal("the probe needs terma's line, with its token, left behind")
	}
	if info, _ := os.Stat(env); info.Mode().Perm() != 0o600 {
		t.Errorf(".env holding the relay's token is %v after a partial teardown, want 0600", info.Mode().Perm())
	}
}

func TestRelayEnvEditedAfterSetup(t *testing.T) {
	a, env := ompIn(t)
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(read(t, env), "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=http://127.0.0.1:43180/"+relayToken+"/v1/logs", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=https://mine.example/v1/logs", 1)
	write(t, env, text, 0o600)
	if pointed, _ := a.RelayPointed("127.0.0.1:43180"); pointed {
		t.Error("a per-signal endpoint elsewhere still reads as pointed at the relay")
	}
	res, err := a.UnconfigureRelay(context.Background(), relayToken)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT") }) {
		t.Errorf("teardown did not name the key it left: %v", res.Notes)
	}
	if got := read(t, env); got != "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=https://mine.example/v1/logs\n" {
		t.Errorf("teardown left:\n%s", got)
	}
}

func TestRelayEnvExporterListWithoutOTLP(t *testing.T) {
	a, env := ompIn(t)
	write(t, env, "OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:43180/"+relayToken+"\nOTEL_TRACES_EXPORTER=console\n", 0o600)
	st, err := a.Harness().Status()
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(st.Signals, harness.SignalTraces) {
		t.Errorf("traces read as exported though their exporter is console: %v", st.Signals)
	}
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, env), "OTEL_TRACES_EXPORTER=otlp\n") {
		t.Errorf("setup left traces off:\n%s", read(t, env))
	}
	if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, env), "OTEL_TRACES_EXPORTER=console\n") {
		t.Errorf("teardown did not restore the list:\n%s", read(t, env))
	}
}

func TestRelayEnvShadowsSwitchesItDidNotFind(t *testing.T) {
	a, env := ompIn(t)
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	f, err := loadEnvFile(env)
	if err != nil {
		t.Fatal(err)
	}
	values := f.values()
	want := map[string]string{envSDKDisabled: "false"}
	for _, s := range harness.AllSignals {
		want[signalExporterKey(s)] = exporterOTLP
		want[signalKey(s, "PROTOCOL")] = harness.ProtocolHTTPProtobuf
	}
	for key, v := range want {
		if values[key] != v {
			t.Errorf("%s = %q, want %q", key, values[key], v)
		}
	}
	if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(env); err == nil && strings.Contains(string(got), "OTEL_") {
		t.Errorf("teardown left:\n%s", got)
	}
}

func TestRelayEnvKeepsAnExporterListNamingOTLP(t *testing.T) {
	a, env := ompIn(t)
	write(t, env, "OTEL_TRACES_EXPORTER=console,otlp\n", 0o600)
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	if got := read(t, env); !strings.Contains(got, "OTEL_TRACES_EXPORTER=console,otlp\n") {
		t.Errorf("setup replaced a list that names otlp:\n%s", got)
	}
	if pointed, _ := a.RelayPointed("127.0.0.1:43180"); !pointed {
		t.Error("the .env does not read as pointed at the relay")
	}
}

func TestRelayEnvRetiresTheTokenHeader(t *testing.T) {
	a, env := ompIn(t)
	write(t, env, "OTEL_EXPORTER_OTLP_TRACES_HEADERS=x-team=blue\n", 0o600)
	auth := "authorization=Bearer%20" + relayToken
	headers := []string{harness.EnvOTLPHeaders, signalKey(harness.SignalTraces, "HEADERS")}
	blue := "x-team=blue"
	earlier := harness.NewJournal(name, env, map[string]string{headers[1]: blue}, map[string]string{headers[0]: auth, headers[1]: auth, ompCaptureContentEnv: "full"}, nil, nil, nil)
	if err := earlier.Save(a.ConfigDir); err != nil {
		t.Fatal(err)
	}
	write(t, env, headers[1]+"="+auth+"\n"+headers[0]+"="+auth+"\n"+ompCaptureContentEnv+"=full\n", 0o600)

	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	after := read(t, env)
	if strings.Contains(strings.ToLower(after), "authorization") || strings.Contains(after, ompCaptureContentEnv) || !strings.Contains(after, headers[1]+"="+blue+"\n") {
		t.Fatalf("setup kept a token header or content capture, or lost the developer's header:\n%s", after)
	}
	if pointed, _ := a.RelayPointed("127.0.0.1:43180"); !pointed {
		t.Error("the .env does not read as pointed at the relay")
	}
	if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
		t.Fatal(err)
	}
	if got := read(t, env); got != headers[1]+"="+blue+"\n" {
		t.Errorf("teardown left:\n%s", got)
	}
}

func TestRelayEnvTracesOffIsNotPointed(t *testing.T) {
	for _, line := range []string{"OTEL_TRACES_EXPORTER=none", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL=grpc"} {
		a, env := ompIn(t)
		if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
			t.Fatal(err)
		}
		write(t, env, read(t, env)+line+"\n", 0o600)
		if pointed, _ := a.RelayPointed("127.0.0.1:43180"); pointed {
			t.Errorf("with %s the .env still reads as pointed at the relay", line)
		}
	}
}

func TestRelayEnvFailedReconnectKeepsTheJournal(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	a, env := ompIn(t)
	auth := "authorization=Bearer%20" + relayToken
	earlier := harness.NewJournal(name, env, map[string]string{}, map[string]string{harness.EnvOTLPHeaders: auth}, nil, nil, nil)
	if err := earlier.Save(a.ConfigDir); err != nil {
		t.Fatal(err)
	}
	write(t, env, harness.EnvOTLPHeaders+"="+auth+"\n", 0o600)
	if err := os.Chmod(filepath.Dir(env), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(env), 0o700) })

	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err == nil {
		t.Fatal("setup wrote into a read-only directory")
	}
	j, err := harness.LoadJournal(a.ConfigDir, name, env)
	if err != nil || j == nil {
		t.Fatalf("journal = %v, %v", j, err)
	}
	if j.Installed[harness.EnvOTLPHeaders] != auth {
		t.Errorf("the restored journal lost the header it installed: %v", j.Installed)
	}
}

func TestRelayEnvSymlinkedTeardown(t *testing.T) {
	a, env := ompIn(t)
	target := filepath.Join(t.TempDir(), "dotfiles", "omp.env")
	write(t, target, "", 0o600)
	if err := os.MkdirAll(filepath.Dir(env), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, env); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(read(t, target), relayToken) {
			t.Fatal("setup did not write through the link")
		}
		if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
			t.Fatal(err)
		}
		if got := read(t, target); got != "" {
			t.Fatalf("after teardown the linked file holds:\n%s", got)
		}
	}
	if info, err := os.Lstat(env); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link is gone: %v, %v", info, err)
	}
}

func TestAgentDirFollowsOmp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, tc := range []struct{ agentDir, configDir, want string }{
		{"", "", filepath.Join(home, ".omp", "agent", ".env")},
		{"", ".omp-work", filepath.Join(home, ".omp-work", "agent", ".env")},
		{filepath.Join(home, "custom"), ".omp-work", filepath.Join(home, "custom", ".env")},
	} {
		t.Setenv(envAgentDir, tc.agentDir)
		t.Setenv(envConfigDir, tc.configDir)
		if got, err := (exporter{}).ConfigPath(); err != nil || got != tc.want {
			t.Errorf("PI_CODING_AGENT_DIR=%q PI_CONFIG_DIR=%q: %s, %v; want %s", tc.agentDir, tc.configDir, got, err, tc.want)
		}
	}
}

func TestConfigureRelayReplacesLegacyFiles(t *testing.T) {
	a, env := ompIn(t)
	dir := filepath.Dir(env)
	legacy := filepath.Join(dir, "extensions", "terma-relay.ts")
	hook := filepath.Join(dir, "hooks", "pre", "terma.ts")
	write(t, legacy, "// Terma extension for Pi (@earendil-works/pi-coding-agent) and omp\nconst CONFIG = {}\n", 0o600)
	write(t, hook, "// my own pre hook\n", 0o644)

	res, err := a.ConfigureRelay(context.Background(), relayConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Errorf("the legacy extension is still there: %v", err)
	}
	if read(t, hook) != "// my own pre hook\n" {
		t.Error("setup removed a hook terma did not write")
	}
	ext := filepath.Join(dir, "extensions", "terma-omp.ts")
	body := read(t, ext)
	hookCommand, err := json.Marshal([]string{testTerma, "hook"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"hookCommand":` + string(hookCommand)} {
		if !strings.Contains(body, want) {
			t.Errorf("extension lacks %s", want)
		}
	}
	if strings.Contains(body, relayToken) {
		t.Error("the extension holds the relay's token; only the .env should")
	}
	for _, want := range []string{env, ext, legacy} {
		if !slices.Contains(res.Paths, want) {
			t.Errorf("result paths %v lack %s", res.Paths, want)
		}
	}

	if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ext); !os.IsNotExist(err) {
		t.Errorf("teardown left the extension: %v", err)
	}
}

func TestConfigureRelayWithoutTheExtensionLeavesTheEnv(t *testing.T) {
	a, env := ompIn(t)
	write(t, env, "OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example\n", 0o600)
	write(t, filepath.Join(filepath.Dir(env), "extensions"), "not a directory\n", 0o600)
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err == nil {
		t.Fatal("setup succeeded without its extension")
	}
	if got := read(t, env); got != "OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example\n" {
		t.Fatalf(".env = %q", got)
	}
}

func TestShellExportsConflict(t *testing.T) {
	_, _ = ompIn(t)
	e := harness.Exporter{Endpoint: "http://127.0.0.1:43180"}
	t.Setenv(signalKey(harness.SignalLogs, "ENDPOINT"), "http://127.0.0.1:43180/v1/logs")
	t.Setenv(harness.EnvOTLPEndpoint, "https://collector.example")
	t.Setenv(harness.EnvOTLPProtocol, "grpc")
	if c := ompConflicts(e); len(c) != 0 {
		t.Fatalf("the relay's own or the common endpoint or protocol is a conflict: %+v", c)
	}
	t.Setenv(signalKey(harness.SignalTraces, "ENDPOINT"), "https://collector.example/v1/traces")
	t.Setenv(ompCaptureContentEnv, "summary")
	c := ompConflicts(e)
	if len(c) != 2 || c[0].Key != signalKey(harness.SignalTraces, "ENDPOINT") || !c[0].Credential || c[1].Key != ompCaptureContentEnv || !c[1].Advisory {
		t.Fatalf("conflicts = %+v", c)
	}
}

func TestShellExportsSwitchingSignalsOff(t *testing.T) {
	_, _ = ompIn(t)
	e := harness.Exporter{Endpoint: "http://127.0.0.1:43180"}
	t.Setenv(signalExporterKey(harness.SignalTraces), "otlp,console")
	if c := ompConflicts(e); len(c) != 0 {
		t.Fatalf("an exporter list naming otlp is a conflict: %+v", c)
	}
	for _, c := range []struct {
		key, value string
		advisory   bool
	}{
		{envSDKDisabled, "true", false},
		{signalExporterKey(harness.SignalTraces), "none", false},
		{signalKey(harness.SignalTraces, "PROTOCOL"), "grpc", false},
		{signalExporterKey(harness.SignalMetrics), "console", true},
		{signalKey(harness.SignalLogs, "PROTOCOL"), "grpc", true},
	} {
		t.Run(c.key, func(t *testing.T) {
			t.Setenv(c.key, c.value)
			got := ompConflicts(e)
			if len(got) != 1 || got[0].Key != c.key || got[0].Advisory != c.advisory || got[0].Scope != harness.ScopeEnvironment {
				t.Fatalf("conflicts = %+v", got)
			}
		})
	}
}

func TestRelayPointedNeedsTheCurrentExtension(t *testing.T) {
	a, _ := ompIn(t)
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	dir, err := ompAgentDir()
	if err != nil {
		t.Fatal(err)
	}
	ext := filepath.Join(dir, extensionPath)
	if pointed, _ := a.RelayPointed("127.0.0.1:43180"); !pointed {
		t.Fatal("a fresh setup does not read as pointed")
	}
	if _, _, problem := a.RelayProblem("127.0.0.1:43180"); problem {
		t.Fatal("a fresh setup reports a problem")
	}
	otherTerma := filepath.Join(t.TempDir(), "terma")
	write(t, otherTerma, "#!/bin/sh\n", 0o755)
	other, err := renderExtension([]string{otherTerma, "hook"}, "http://127.0.0.1:43180")
	if err != nil {
		t.Fatal(err)
	}
	quoted, err := json.Marshal([]string{otherTerma, "hook"})
	if err != nil {
		t.Fatal(err)
	}
	hookCommand := `"hookCommand":` + string(quoted)
	storeDetail, storeFix := "Nix store", nixStoreFix
	if runtime.GOOS == "windows" {
		storeDetail, storeFix = "missing or non-executable", "terma setup"
	}
	for _, c := range []struct {
		name, text string
		pointed    bool
		detail     string
		fix        string
	}{
		{"another hook command", other, true, "", ""},
		{"an older extension", strings.Replace(other, "omp-session-start", "omp-session-begin", 1), false, extensionPath, "terma setup"},
		{"the bare template", extensionTemplate, false, extensionPath, "terma setup"},
		{"an empty hook command", strings.Replace(other, hookCommand, `"hookCommand":[]`, 1), false, extensionPath, "terma setup"},
		{"an empty hook executable", strings.Replace(other, hookCommand, `"hookCommand":[""]`, 1), false, extensionPath, "terma setup"},
		{"a missing hook executable", strings.Replace(other, hookCommand, `"hookCommand":["/nonexistent/terma","hook"]`, 1), false, "missing or non-executable", "terma setup"},
		{"a Nix store hook executable", strings.Replace(other, hookCommand, `"hookCommand":["/nix/store/0000-terma/bin/terma","hook"]`, 1), false, storeDetail, storeFix},
		{"another relay's address", strings.Replace(other, `"relay":"http://127.0.0.1:43180"`, `"relay":"http://127.0.0.1:43181"`, 1), false, extensionPath, "terma setup"},
		{"the developer's own file", "export default function () {}\n", false, extensionPath, "terma setup"},
		{"missing", "", false, extensionPath, "terma setup"},
	} {
		if c.text == "" {
			if err := os.Remove(ext); err != nil {
				t.Fatal(err)
			}
		} else {
			write(t, ext, c.text, 0o600)
		}
		if pointed, known := a.RelayPointed("127.0.0.1:43180"); !known || pointed != c.pointed {
			t.Errorf("%s: pointed %v, want %v", c.name, pointed, c.pointed)
		}
		detail, fix, problem := a.RelayProblem("127.0.0.1:43180")
		if problem == c.pointed || !c.pointed && (!strings.Contains(detail, c.detail) || fix != c.fix) {
			t.Errorf("%s: problem %v %q %q", c.name, problem, detail, fix)
		}
	}
}

func TestRelayEnvTeardownRestoresTheEntryVerbatim(t *testing.T) {
	cases := map[string]struct{ before, after string }{
		"every quote, unquoted": {"OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example/a'b\"c`d\n", ""},
		"export and comment":    {"export OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example:4318   # company\n", ""},
		"crlf":                  {"OTEL_EXPORTER_OTLP_ENDPOINT='https://collector.example'\r\nA=1\r\n", ""},
		"multiline":             {"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=\"https://collector.example\nv1\"\nA=1\n", ""},
		"written twice": {
			"A=1\nOTEL_EXPORTER_OTLP_ENDPOINT=https://first.example # first\nB=2\nOTEL_EXPORTER_OTLP_ENDPOINT=https://second.example\n",
			"A=1\nOTEL_EXPORTER_OTLP_ENDPOINT=https://first.example # first\nOTEL_EXPORTER_OTLP_ENDPOINT=https://second.example\nB=2\n",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			before, after := c.before, cmp.Or(c.after, c.before)
			a, env := ompIn(t)
			write(t, env, before, 0o600)
			want, err := loadEnvFile(env)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
				t.Fatal(err)
			}
			if _, err := a.UnconfigureRelay(context.Background(), relayToken); err != nil {
				t.Fatal(err)
			}
			if got := read(t, env); got != after {
				t.Errorf("teardown left:\n%q\nwant:\n%q", got, after)
			}
			got, err := loadEnvFile(env)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got.values(), want.values()) {
				t.Errorf("teardown reads as %q, want %q", got.values(), want.values())
			}
		})
	}
}

func TestRelayEnvLeavesALineInsideAQuotedValue(t *testing.T) {
	for _, q := range []string{`"`, `'`, "`"} {
		a, env := ompIn(t)
		note := "NOTE=" + q + `one\` + q + "\nOTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example\ntwo" + q + "\n"
		write(t, env, note, 0o600)
		if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
			t.Fatal(err)
		}
		after := read(t, env)
		if !strings.HasPrefix(after, note) {
			t.Errorf("%s: setup rewrote the inside of NOTE's value:\n%s", q, after)
		}
		f, err := loadEnvFile(env)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.values()["NOTE"]; strings.Contains(got, relayToken) {
			t.Errorf("%s: NOTE holds the relay's token: %q", q, got)
		}
		if got := f.values()[harness.EnvOTLPEndpoint]; got != "http://127.0.0.1:43180/"+relayToken {
			t.Errorf("%s: the common endpoint is %q", q, got)
		}
	}
}

func TestRelayEnvRefusesAFileItCannotReadWithCertainty(t *testing.T) {
	a, env := ompIn(t)
	const before = "A=1\rOTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example\n"
	write(t, env, before, 0o600)
	_, err := a.ConfigureRelay(context.Background(), relayConfig())
	if err == nil || !strings.Contains(err.Error(), env) {
		t.Fatalf("setup edited a .env it cannot read with certainty: %v", err)
	}
	if got := read(t, env); got != before {
		t.Errorf("the refused .env changed:\n%q", got)
	}
}

func TestRelayEnvASignalSentElsewhereIsNotPointed(t *testing.T) {
	const relay = "http://127.0.0.1:43180/" + relayToken
	for name, extra := range map[string]string{
		"logs elsewhere":    "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=https://collector.example/ingest/v1/logs\n",
		"metrics elsewhere": "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT=https://collector.example/ingest/v1/metrics\n",
		"only traces on the relay": "OTEL_EXPORTER_OTLP_ENDPOINT=https://collector.example/ingest\n" +
			"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=" + relay + "/v1/traces\n" +
			"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT=\nOTEL_EXPORTER_OTLP_METRICS_ENDPOINT=\n",
	} {
		a, env := ompIn(t)
		if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
			t.Fatal(err)
		}
		write(t, env, read(t, env)+extra, 0o600)
		if pointed, _ := a.RelayPointed("127.0.0.1:43180"); pointed {
			t.Errorf("%s: the .env still reads as pointed at the relay", name)
		}
	}
}

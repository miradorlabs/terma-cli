package copilot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tailscale/hujson"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
)

var relay = agents.RelayConfig{Endpoint: "http://" + relayAddr, Token: "tok-0123456789abcdef"}

const relayAddr = "127.0.0.1:43180"

func sandbox(t *testing.T) (Agent, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("AppData", filepath.Join(home, "appdata"))
	t.Setenv("VSCODE_APPDATA", "")
	t.Setenv("COPILOT_HOME", filepath.Join(home, "copilot"))
	t.Setenv("ZDOTDIR", "")
	t.Setenv("SHELL", "/bin/nu")
	t.Setenv("PATH", "")
	t.Setenv("TERMA_SHELL_LAUNCHERS", "")
	for _, name := range append(append(append(slices.Clone(shellEndpoints), shellProtocols...), tlsVariables...), shellExporterType) {
		t.Setenv(name, "")
	}
	base, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	user := filepath.Join(base, "Code", "User")
	if err := os.MkdirAll(filepath.Join(user, "globalStorage", copilotStorage), 0o700); err != nil {
		t.Fatal(err)
	}
	return Agent{ConfigDir: filepath.Join(home, "terma")}, filepath.Join(user, "settings.json")
}

func settingsOf(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := hujson.Standardize(data)
	if err != nil {
		t.Fatalf("settings no longer parse: %v\n%s", err, data)
	}
	doc := map[string]any{}
	if err := json.Unmarshal(plain, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func configure(t *testing.T, a Agent) agents.RelayResult {
	t.Helper()
	res, err := a.ConfigureRelay(context.Background(), relay)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func unconfigure(t *testing.T, a Agent, token string) agents.RelayResult {
	t.Helper()
	res, err := a.UnconfigureRelay(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func noted(res agents.RelayResult, text string) bool {
	return slices.ContainsFunc(res.Notes, func(n string) bool { return strings.Contains(n, text) })
}

const handWritten = `// My settings
{
  // Editor
  "editor.fontSize": 13, /* was 12 */
  "files.exclude": {
    "**/.git": true, // noise
  },
  "workbench.colorTheme": "Default Dark Modern",
}
`

func TestConnectChangesOnlyItsOwnSettings(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.WriteFile(settings, []byte(handWritten), 0o644); err != nil {
		t.Fatal(err)
	}
	res := configure(t, a)
	if len(res.Paths) != 1 || res.Paths[0] != settings || len(res.Notes) != 1 || !noted(res, "Restart VS Code") {
		t.Fatalf("configure: %+v", res)
	}
	data, _ := os.ReadFile(settings)
	added := `
  "chat.agentHost.otel.enabled": true,
  "chat.agentHost.otel.exporterType": "otlp-http",
  "chat.agentHost.otel.otlpEndpoint": "http://127.0.0.1:43180/tok-0123456789abcdef/v1/traces",
  "chat.agentHost.otel.captureContent": true,
  "settingsSync.ignoredSettings": ["chat.agentHost.otel.enabled","chat.agentHost.otel.exporterType","chat.agentHost.otel.otlpEndpoint","chat.agentHost.otel.captureContent"],`
	if want := strings.Replace(handWritten, "{", "{"+added, 1); string(data) != want {
		t.Fatalf("settings after setup:\n%s\nwant:\n%s", data, want)
	}
	if strings.Contains(string(data), "github.copilot.chat.otel") {
		t.Fatal("setup switched on the exporter VS Code copies into its extensions' environment")
	}
	if info, _ := os.Stat(settings); info.Mode().Perm() != 0o600 {
		t.Errorf("settings are %v: the endpoint carries the relay's token", info.Mode().Perm())
	}
	if pointed, known := a.RelayPointed("127.0.0.1:43180"); !pointed || !known {
		t.Errorf("RelayPointed = %v, %v", pointed, known)
	}
	if pointed, _ := a.RelayPointed("127.0.0.1:4319"); pointed {
		t.Error("reads as pointed at an address the relay is not on")
	}
	if again := configure(t, a); len(again.Notes) > 0 {
		t.Fatalf("a second configure: %+v", again)
	}
	if undone := unconfigure(t, a, relay.Token); len(undone.Paths) != 1 || len(undone.Notes) > 0 {
		t.Fatalf("unconfigure: %+v", undone)
	}
	if data, _ := os.ReadFile(settings); string(data) != handWritten {
		t.Fatalf("settings after undo:\n%s", data)
	}
	if left, _ := filepath.Glob(filepath.Join(a.ConfigDir, "setup", "*")); len(left) > 0 {
		t.Errorf("the record of what setup replaced outlived the undo: %v", left)
	}
}

func TestDisconnectRestoresTheDevelopersOwn(t *testing.T) {
	a, settings := sandbox(t)
	mine := `{
	"chat.agentHost.otel.otlpEndpoint": "http://localhost:4318", // ours
	"chat.agentHost.otel.exporterType": "file",
	"chat.agentHost.otel.captureContent": false,
	"settingsSync.ignoredSettings": [
		"editor.fontSize" // per machine
	]
}
`
	if err := os.WriteFile(settings, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	doc := settingsOf(t, settings)
	ignored, _ := doc[syncIgnored].([]any)
	if doc[hostEndpoint] != "http://127.0.0.1:43180/tok-0123456789abcdef/v1/traces" || doc[hostExporter] != otlpHTTP || doc[hostContent] != true || len(ignored) != 5 || ignored[0] != "editor.fontSize" {
		t.Fatalf("settings after setup: %v", doc)
	}
	if data, _ := os.ReadFile(settings); !strings.Contains(string(data), "// ours") {
		t.Fatalf("the developer's comment went with their value:\n%s", data)
	}
	if undone := unconfigure(t, a, relay.Token); len(undone.Paths) != 1 {
		t.Fatalf("unconfigure: %+v", undone)
	}
	if data, _ := os.ReadFile(settings); string(data) != mine {
		t.Fatalf("settings after undo:\n%s", data)
	}

	configure(t, a)
	data, _ := os.ReadFile(settings)
	edited := strings.Replace(string(data), `"http://127.0.0.1:43180/tok-0123456789abcdef/v1/traces"`, `"http://localhost:9999"`, 1)
	edited = strings.Replace(edited, "\t\"chat.agentHost.otel.captureContent\": true,\n", "", 1)
	if err := os.WriteFile(settings, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	undone := unconfigure(t, a, relay.Token)
	if len(undone.Notes) != 1 || !noted(undone, hostEndpoint) {
		t.Fatalf("unconfigure after the developer's edits: %+v", undone)
	}
	if doc := settingsOf(t, settings); doc[hostEndpoint] != "http://localhost:9999" || doc[hostEnabled] != nil {
		t.Fatalf("settings after undo: %v", doc)
	}
	if again := unconfigure(t, a, relay.Token); len(again.Notes) > 1 {
		t.Fatalf("a second unconfigure: %+v", again)
	}
}

func TestSetupAgainWithoutItsRecordStillUndoes(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.WriteFile(settings, []byte(handWritten), 0o644); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	if err := os.RemoveAll(filepath.Join(a.ConfigDir, "setup")); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	if undone := unconfigure(t, a, relay.Token); len(undone.Paths) != 1 || len(undone.Notes) > 0 {
		t.Fatalf("unconfigure: %+v", undone)
	}
	if data, _ := os.ReadFile(settings); string(data) != handWritten {
		t.Fatalf("settings after undo:\n%s", data)
	}
}

func TestSettingsTermaLeavesAlone(t *testing.T) {
	a, settings := sandbox(t)
	broken := "{ \"editor.fontSize\": 13,, }\n"
	if err := os.WriteFile(settings, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := configure(t, a); len(res.Paths) > 0 || !res.Pending || !noted(res, "does not parse") || noted(res, "Restart") {
		t.Fatalf("a settings file that does not parse: %+v", res)
	}
	if data, _ := os.ReadFile(settings); string(data) != broken {
		t.Fatalf("settings changed:\n%s", data)
	}
	if left, _ := filepath.Glob(filepath.Join(a.ConfigDir, "setup", "*")); len(left) > 0 {
		t.Errorf("a record of settings terma never wrote: %v", left)
	}
	for _, token := range []string{relay.Token, ""} {
		if undone := unconfigure(t, a, token); len(undone.Paths) > 0 {
			t.Fatalf("unconfigure(%q) = %+v", token, undone)
		}
	}
	if err := os.RemoveAll(filepath.Join(filepath.Dir(settings), "globalStorage")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := configure(t, a); len(res.Paths) > 0 || !res.Pending || !noted(res, "nothing of Copilot's to point at the relay yet") {
		t.Fatalf("configure with no Copilot in VS Code: %+v", res)
	}
	if data, _ := os.ReadFile(settings); string(data) != "{}\n" {
		t.Fatalf("wrote settings for an editor Copilot never ran in:\n%s", data)
	}
	if _, known := a.RelayPointed("127.0.0.1:43180"); known {
		t.Error("claims to know where a CLI's environment points")
	}
}

func TestConnectCreatesSettingsAndUndoesWithoutItsRecord(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.Chmod(filepath.Dir(settings), 0o500); err != nil {
		t.Fatal(err)
	}
	res, err := a.ConfigureRelay(context.Background(), relay)
	if ros, ok := config.ReadOnlyErrors(err); !ok || len(ros) != 1 || ros[0].Path != settings || len(res.Paths) > 0 {
		t.Fatalf("configure into a read-only directory: %+v, %v", res, err)
	}
	if left, _ := filepath.Glob(filepath.Join(a.ConfigDir, "setup", "*")); len(left) > 0 {
		t.Fatalf("a failed write left its record: %v", left)
	}
	if err := os.Chmod(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}

	configure(t, a)
	if doc := settingsOf(t, settings); len(doc) != 5 || doc[hostEndpoint] != "http://127.0.0.1:43180/tok-0123456789abcdef/v1/traces" {
		t.Fatalf("new settings: %v", doc)
	}
	if err := os.RemoveAll(filepath.Join(a.ConfigDir, "setup")); err != nil {
		t.Fatal(err)
	}
	if undone := unconfigure(t, a, "another-token"); len(undone.Paths) > 0 {
		t.Fatalf("unconfigure with another relay's token: %+v", undone)
	}
	if undone := unconfigure(t, a, relay.Token); len(undone.Paths) != 1 {
		t.Fatalf("unconfigure without the record: %+v", undone)
	}
	if data, _ := os.ReadFile(settings); string(data) != "{}\n" {
		t.Fatalf("settings after undo:\n%q", data)
	}
}

func TestConnectSaysWhenItCannotKeepSettingsOffSync(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.WriteFile(settings, []byte("{\n  \"settingsSync.ignoredSettings\": \"editor.fontSize\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := configure(t, a)
	if !noted(res, syncIgnored) || !noted(res, hostEndpoint) {
		t.Fatalf("notes: %q", res.Notes)
	}
	if doc := settingsOf(t, settings); doc[syncIgnored] != "editor.fontSize" || doc[hostEnabled] != true {
		t.Fatalf("settings: %v", doc)
	}
}

func TestSetupLeavesVSCodeAloneUnderAShellEndpoint(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.WriteFile(settings, []byte(handWritten), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+relayAddr)
	if res := configure(t, a); len(res.Paths) != 1 || res.Pending {
		t.Fatalf("configure beside the relay's own address: %+v", res)
	}
	if _, _, problem := a.RelayProblem(relayAddr); problem {
		t.Fatal("a problem beside the relay's own address")
	}

	for name, value := range map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT":        "http://localhost:4318",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "https://user:secret@otel.example.com/v1/traces",
		"COPILOT_OTEL_ENDPOINT":              "http://127.0.0.1:4317",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://"+relayAddr)
			configure(t, a)
			t.Setenv(name, value)
			res := configure(t, a)
			if len(res.Paths) > 0 || !res.Pending || !noted(res, name+" is exported in your shell") || !noted(res, "restart VS Code") {
				t.Fatalf("configure beside a collector: %+v", res)
			}
			if strings.Contains(strings.Join(res.Notes, " "), "secret") {
				t.Fatalf("a note printed the endpoint, which holds a credential: %q", res.Notes)
			}
			if data, _ := os.ReadFile(settings); string(data) != handWritten {
				t.Fatalf("the settings an earlier setup wrote are still there:\n%s", data)
			}
			if again := configure(t, a); noted(again, "restart VS Code") {
				t.Fatalf("a second configure: %+v", again)
			}
			if pointed, known := a.RelayPointed(relayAddr); pointed || known {
				t.Errorf("RelayPointed = %v, %v: setup running again would not fix this", pointed, known)
			}
			detail, fix, problem := a.RelayProblem(relayAddr)
			if !problem || !strings.Contains(detail, name) || !strings.Contains(fix, "unset") || strings.Contains(detail+fix, "secret") {
				t.Fatalf("RelayProblem = %q, %q, %v", detail, fix, problem)
			}
		})
	}
}

func TestShellTLSKeepsVSCodeFromTheRelay(t *testing.T) {
	for _, name := range tlsVariables {
		t.Run(name, func(t *testing.T) {
			a, _ := sandbox(t)
			t.Setenv(name, "/etc/otel/secret-ca.pem")
			res := configure(t, a)
			if len(res.Paths) != 1 || !res.Pending || !noted(res, name+" exported in your shell") || noted(res, "starts exporting there") ||
				strings.Contains(strings.Join(res.Notes, " "), "secret") {
				t.Fatalf("configure beside a TLS setting: %+v", res)
			}
			if pointed, known := a.RelayPointed(relayAddr); pointed || known {
				t.Errorf("RelayPointed = %v, %v: setup running again would not fix this", pointed, known)
			}
			detail, fix, problem := a.RelayProblem(relayAddr)
			if !problem || !strings.Contains(detail, name) || !strings.Contains(fix, "unset "+name) || strings.Contains(detail+fix, "secret") {
				t.Fatalf("RelayProblem = %q, %q, %v", detail, fix, problem)
			}
			t.Setenv(name, "")
			if _, _, problem := a.RelayProblem(relayAddr); problem {
				t.Fatal("a problem once the variable is gone")
			}
			if pointed, known := a.RelayPointed(relayAddr); !pointed || !known {
				t.Errorf("RelayPointed once the variable is gone = %v, %v", pointed, known)
			}
		})
	}
}

func TestShellTLSBeforeSetupStillAsksForSetup(t *testing.T) {
	a, _ := sandbox(t)
	t.Setenv("OTEL_EXPORTER_OTLP_CERTIFICATE", "/etc/otel/ca.pem")
	if pointed, known := a.RelayPointed(relayAddr); pointed || !known {
		t.Fatalf("RelayPointed before setup = %v, %v; want not pointed, known", pointed, known)
	}
}

func TestShellTLSNamesEverySetting(t *testing.T) {
	a, _ := sandbox(t)
	configure(t, a)
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "/etc/otel/client.pem")
	t.Setenv("OTEL_EXPORTER_OTLP_CLIENT_KEY", "/etc/otel/client.key")
	_, fix, problem := a.RelayProblem(relayAddr)
	if want := "unset OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE OTEL_EXPORTER_OTLP_CLIENT_KEY "; !problem || !strings.HasPrefix(fix, want) {
		t.Fatalf("RelayProblem fix = %q, %v; want it to start %q", fix, problem, want)
	}
}

func TestUndoGoesByItsRecord(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.WriteFile(settings, []byte(handWritten), 0o644); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	if err := os.RemoveAll(filepath.Join(filepath.Dir(settings), "globalStorage")); err != nil {
		t.Fatal(err)
	}
	if undone := unconfigure(t, a, relay.Token); len(undone.Paths) != 1 {
		t.Fatalf("unconfigure: %+v", undone)
	}
	if data, _ := os.ReadFile(settings); string(data) != handWritten {
		t.Fatalf("settings after undo:\n%s", data)
	}
	if left, _ := filepath.Glob(filepath.Join(a.ConfigDir, "setup", "*")); len(left) > 0 {
		t.Errorf("the record outlived the undo: %v", left)
	}
}

func TestUndoPassesOverSettingsItNeverWrote(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.Mkdir(settings, 0o700); err != nil {
		t.Fatal(err)
	}
	insiders := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(settings))), "Code - Insiders", "User")
	if err := os.MkdirAll(insiders, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(insiders, "gone.json"), filepath.Join(insiders, "settings.json")); err != nil {
		t.Skip("no symbolic links here")
	}
	if undone, err := a.UnconfigureRelay(context.Background(), relay.Token); err != nil || len(undone.Paths) > 0 {
		t.Fatalf("unconfigure = %+v, %v", undone, err)
	}
}

func TestShellEndpointUndoesByItsRecordToo(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.WriteFile(settings, []byte(handWritten), 0o644); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	if err := os.RemoveAll(filepath.Join(filepath.Dir(settings), "globalStorage")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "http://localhost:4318/v1/metrics")
	res := configure(t, a)
	if !noted(res, "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT is exported in your shell") || !noted(res, "took out") {
		t.Fatalf("configure: %+v", res)
	}
	if data, _ := os.ReadFile(settings); string(data) != handWritten {
		t.Fatalf("an earlier setup's settings are still there:\n%s", data)
	}
	if again := configure(t, a); noted(again, "exported in your shell") {
		t.Fatalf("a second configure: %+v", again)
	}
}

func TestUndoTakesItsNamesOutOfAnEditedSyncList(t *testing.T) {
	a, settings := sandbox(t)
	if err := os.WriteFile(settings, []byte("{\n  \"settingsSync.ignoredSettings\": [\"editor.fontSize\"]\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	doc := settingsOf(t, settings)
	list, _ := doc[syncIgnored].([]any)
	edited, _ := json.Marshal(append([]any{"window.zoomLevel"}, list...))
	data, _ := os.ReadFile(settings)
	was, _ := json.Marshal(list)
	if !strings.Contains(string(data), string(was)) {
		t.Fatalf("the list is not written as this test expects:\n%s", data)
	}
	if err := os.WriteFile(settings, []byte(strings.Replace(string(data), string(was), string(edited), 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if undone := unconfigure(t, a, relay.Token); len(undone.Notes) > 0 {
		t.Fatalf("unconfigure: %+v", undone)
	}
	after := settingsOf(t, settings)
	if got, _ := json.Marshal(after[syncIgnored]); string(got) != `["window.zoomLevel","editor.fontSize"]` || len(after) != 1 {
		t.Fatalf("settings after undo: %v", after)
	}

	configure(t, a)
	reflowed := `{
  "chat.agentHost.otel.enabled": true,
  "chat.agentHost.otel.exporterType": "otlp-http",
  "chat.agentHost.otel.otlpEndpoint": "http://127.0.0.1:43180/tok-0123456789abcdef/v1/traces",
  "chat.agentHost.otel.captureContent": true,
  "settingsSync.ignoredSettings": [
    "window.zoomLevel", // this screen only
    "chat.agentHost.otel.enabled",
    "chat.agentHost.otel.exporterType",
    "chat.agentHost.otel.otlpEndpoint",
    "chat.agentHost.otel.captureContent",
    "editor.fontSize",
  ]
}
`
	if err := os.WriteFile(settings, []byte(reflowed), 0o600); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	if data, _ := os.ReadFile(settings); string(data) != reflowed {
		t.Fatalf("a setup with nothing to add rewrote the developer's layout:\n%s", data)
	}
	if undone := unconfigure(t, a, relay.Token); len(undone.Notes) > 0 {
		t.Fatalf("unconfigure: %+v", undone)
	}
	want := `{
  "settingsSync.ignoredSettings": [
    "window.zoomLevel", // this screen only
    "editor.fontSize",
  ]
}
`
	if data, _ := os.ReadFile(settings); string(data) != want {
		t.Fatalf("settings after undo:\n%s\nwant:\n%s", data, want)
	}
}

func TestVSCodePointedNeedsTheOTLPExporter(t *testing.T) {
	a, settings := sandbox(t)
	configure(t, a)
	if !vscodePointed(settings, "127.0.0.1:43180") {
		t.Fatal("not pointed after setup")
	}
	data, _ := os.ReadFile(settings)
	if err := os.WriteFile(settings, []byte(strings.Replace(string(data), `"otlp-http"`, `"file"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if vscodePointed(settings, "127.0.0.1:43180") {
		t.Fatal("a file exporter read as pointed at the relay")
	}
}

func TestShellGRPCProtocolIsAConflict(t *testing.T) {
	for _, name := range append(slices.Clone(shellEndpoints), shellExporterType) {
		t.Setenv(name, "")
	}
	for _, name := range shellProtocols {
		t.Setenv(name, "")
	}
	for _, name := range shellProtocols {
		for value, conflict := range map[string]bool{"": false, "http/protobuf": false, "http/json": false, "grpc": true, " GRPC ": true, "http/grpc": true} {
			t.Setenv(name, value)
			if got, set := shellEndpoint("127.0.0.1:43180"); set != conflict || set && got != name {
				t.Errorf("%s=%q: shellEndpoint = %q, %v; want a conflict %v", name, value, got, set, conflict)
			}
		}
		t.Setenv(name, "")
	}
}

func TestRelayURLIsPlainHTTPToTheRelay(t *testing.T) {
	for raw, relay := range map[string]bool{
		"http://127.0.0.1:43180/tok":           true,
		"http://127.0.0.1:43180/tok/v1/traces": true,
		"http://127.0.0.1:43180":               true,
		"http://127.0.0.1:43180/v1/traces":     true,
		`"http://127.0.0.1:43180/tok"`:         true,
		"https://127.0.0.1:43180/tok":          false,
		"HTTPS://127.0.0.1:43180":              false,
		"http://localhost:43180/tok":           false,
		"http://127.0.0.1:4318/v1/traces":      false,
	} {
		if got := relayURL(raw, "127.0.0.1:43180"); got != relay {
			t.Errorf("relayURL(%q) = %v, want %v", raw, got, relay)
		}
	}
}

func TestShellExporterTypeIsAConflict(t *testing.T) {
	for _, name := range shellEndpoints {
		t.Setenv(name, "")
	}
	for value, conflict := range map[string]bool{"": false, "otlp-http": false, " OTLP-HTTP ": false, "otlp-grpc": true, "file": true, " Console ": true} {
		t.Setenv(shellExporterType, value)
		if got, set := shellEndpoint("127.0.0.1:43180"); set != conflict || set && got != shellExporterType {
			t.Errorf("%s=%q: shellEndpoint = %q, %v; want a conflict %v", shellExporterType, value, got, set, conflict)
		}
	}
}

func TestSetupAgainKeepsOwningItsSyncNames(t *testing.T) {
	a, settings := sandbox(t)
	mine := "{\n  \"settingsSync.ignoredSettings\": [\"editor.fontSize\"]\n}\n"
	if err := os.WriteFile(settings, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	data, _ := os.ReadFile(settings)
	if !strings.Contains(string(data), `,"`+hostContent+`"`) {
		t.Fatalf("the list is not written as this test expects:\n%s", data)
	}
	if err := os.WriteFile(settings, []byte(strings.Replace(string(data), `,"`+hostContent+`"`, "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	configure(t, a)
	if undone := unconfigure(t, a, relay.Token); len(undone.Paths) != 1 {
		t.Fatalf("unconfigure: %+v", undone)
	}
	if after := settingsOf(t, settings); len(after) != 1 {
		t.Fatalf("settings after undo: %v", after)
	} else if got, _ := json.Marshal(after[syncIgnored]); string(got) != `["editor.fontSize"]` {
		t.Fatalf("sync-ignore list after undo: %s", got)
	}
}

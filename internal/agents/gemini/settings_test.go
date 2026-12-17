package gemini

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestConnectRelayWritesTelemetryAndHooks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_CLI_HOME", home)
	t.Setenv("HOME", home)
	settings, err := settingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	initial := `{"theme":"dark","telemetry":{"useCollector":true},"hooks":{"BeforeTool":[{"matcher":"*","hooks":[{"type":"command","command":"echo mine"}]}],"AfterTool":[{"matcher":"*","hooks":[{"type":"command","command":"echo keep"}]}]}}`
	if err := os.WriteFile(settings, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}
	legacy, err := legacyExtensionDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(legacy, "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "gemini-extension.json"), []byte(`{"name":"terma"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	paths, err := connectRelay("http://127.0.0.1:43180/tok", []string{"/Users/x y/terma", "hook"})
	if err != nil || !slices.Equal(paths, []string{settings}) {
		t.Fatalf("connect: %q %v", paths, err)
	}
	var doc struct {
		Theme     string                     `json:"theme"`
		Telemetry map[string]any             `json:"telemetry"`
		Hooks     map[string][]hookGroupView `json:"hooks"`
	}
	data, _ := os.ReadFile(settings)
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Theme != "dark" || doc.Telemetry["useCollector"] != true || doc.Telemetry["otlpEndpoint"] != "http://127.0.0.1:43180/tok" || doc.Telemetry["enabled"] != true {
		t.Fatalf("settings: %s", data)
	}
	if info, _ := os.Stat(settings); info.Mode().Perm() != 0o600 {
		t.Errorf("settings are %v: the endpoint carries the relay's token", info.Mode().Perm())
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Errorf("legacy extension still exists: %v", err)
	}
	if len(doc.Hooks["BeforeTool"]) != 1 || doc.Hooks["BeforeTool"][0].Hooks[0].Command != "echo mine" {
		t.Errorf("unrelated user hook lost:\n%s", data)
	}
	if len(doc.Hooks["AfterTool"]) != 2 || doc.Hooks["AfterTool"][0].Hooks[0].Command != "echo keep" {
		t.Errorf("user AfterTool hook not preserved:\n%s", data)
	}
	for _, e := range geminiHookEvents {
		want := `[ -x '/Users/x y/terma' ] && '/Users/x y/terma' hook --user ` + e.terma + ` || true`
		groups := doc.Hooks[e.gemini]
		last := groups[len(groups)-1]
		if len(last.Hooks) != 1 || last.Hooks[0].Command != want {
			t.Errorf("%s hook = %+v, want %q", e.gemini, last, want)
		}
		if wantMatcher := map[bool]string{true: "*"}[e.gemini == "AfterTool"]; last.Matcher != wantMatcher {
			t.Errorf("%s matcher = %q, want %q", e.gemini, last.Matcher, wantMatcher)
		}
	}

	if _, err := connectRelay("http://127.0.0.1:43180/tok2", []string{"/opt/bin/terma", "hook"}); err != nil {
		t.Fatal(err)
	}
	data2, _ := os.ReadFile(settings)
	doc.Hooks = nil
	if err := json.Unmarshal(data2, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Hooks["AfterTool"]) != 2 || len(doc.Hooks["SessionStart"]) != 1 {
		t.Errorf("reconnect duplicated hooks:\n%s", data2)
	}
	if strings.Contains(string(data2), "/Users/x y/terma") || !strings.Contains(string(data2), "/opt/bin/terma") {
		t.Errorf("reconnect did not replace earlier terma path:\n%s", data2)
	}

	for _, bad := range []string{`{not json`, `null`, `{"hooks":"bad"}`, `{"hooks":null}`} {
		if err := os.WriteFile(settings, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := connectRelay("http://127.0.0.1:43180/tok", []string{"terma", "hook"}); err == nil {
			t.Errorf("accepted invalid settings %q", bad)
		}
	}
}

type hookGroupView struct {
	Matcher string `json:"matcher"`
	Hooks   []struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	} `json:"hooks"`
}

func TestRelaySettingsKeepTheirSymlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_CLI_HOME", home)
	t.Setenv("HOME", home)
	settings, err := settingsPath()
	if err != nil {
		t.Fatal(err)
	}
	dotfiles := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(dotfiles, []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfiles, settings); err != nil {
		t.Fatal(err)
	}
	linked := func(stage string) {
		t.Helper()
		if info, err := os.Lstat(settings); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s replaced the settings symlink with a file", stage)
		}
	}
	if _, err := connectRelay("http://127.0.0.1:43180/tok", []string{"terma", "hook"}); err != nil {
		t.Fatal(err)
	}
	linked("connect")
	if data, _ := os.ReadFile(dotfiles); !strings.Contains(string(data), "127.0.0.1:43180/tok") || !strings.Contains(string(data), "gemini-session-start") {
		t.Fatalf("the link's target was not updated:\n%s", data)
	}
	paths, err := disconnectRelay("tok")
	if err != nil || !slices.Contains(paths, settings) {
		t.Fatalf("disconnect: %v %v", paths, err)
	}
	linked("disconnect")
	if data, _ := os.ReadFile(dotfiles); strings.Contains(string(data), "tok") || strings.Contains(string(data), "gemini-session-start") || !strings.Contains(string(data), "dark") {
		t.Fatalf("the link's target after disconnect:\n%s", data)
	}
}

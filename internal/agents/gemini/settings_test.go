package gemini

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestConnectRelayChangesOnlyTelemetry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_CLI_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	settings, err := settingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"theme":"dark","telemetry":{"useCollector":true}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	gotSettings, extension, err := connectRelay("http://127.0.0.1:43180/tok", []string{"/Users/x y/terma", "hook"})
	if err != nil || gotSettings != settings {
		t.Fatalf("connect: %q %v", gotSettings, err)
	}
	var doc struct {
		Theme     string         `json:"theme"`
		Telemetry map[string]any `json:"telemetry"`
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
	hooks, _ := os.ReadFile(filepath.Join(extension, "hooks", "hooks.json"))
	for _, e := range geminiHookEvents {
		if !strings.Contains(string(hooks), `'/Users/x y/terma' 'hook' `+e.terma) {
			t.Errorf("extension hooks lack %s:\n%s", e.terma, hooks)
		}
	}
	if err := os.WriteFile(settings, []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := connectRelay("http://127.0.0.1:43180/tok", []string{"terma", "hook"}); err == nil {
		t.Fatal("a settings file that does not parse was rewritten")
	}
}

func TestRelaySettingsKeepTheirSymlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_CLI_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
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
	if _, _, err := connectRelay("http://127.0.0.1:43180/tok", []string{"terma", "hook"}); err != nil {
		t.Fatal(err)
	}
	linked("connect")
	if data, _ := os.ReadFile(dotfiles); !strings.Contains(string(data), "127.0.0.1:43180/tok") {
		t.Fatalf("the link's target was not updated:\n%s", data)
	}
	paths, err := disconnectRelay("tok")
	if err != nil || !slices.Contains(paths, settings) {
		t.Fatalf("disconnect: %v %v", paths, err)
	}
	linked("disconnect")
	if data, _ := os.ReadFile(dotfiles); strings.Contains(string(data), "tok") || !strings.Contains(string(data), "dark") {
		t.Fatalf("the link's target after disconnect:\n%s", data)
	}
}

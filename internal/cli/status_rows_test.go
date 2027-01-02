package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestTheHomeFoldersOwnClaudeSettingsAreNoRepositorys(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	if out, err := runTerma(t, "setup", "--harness", "claude"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	t.Chdir(home)
	for _, command := range []string{"status", "doctor"} {
		if out, _ := runTerma(t, command); strings.Contains(out, "from this repository") {
			t.Errorf("terma %s in the home folder calls the user's settings a repository's:\n%s", command, out)
		}
	}
	project := t.TempDir()
	put(t, filepath.Join(project, ".claude", "settings.json"), `{"env":{"CLAUDE_CODE_ENABLE_TELEMETRY":"1","OTEL_LOGS_EXPORTER":"otlp","OTEL_EXPORTER_OTLP_ENDPOINT":"http://127.0.0.1:1"}}`)
	t.Chdir(project)
	if out, _ := runTerma(t, "status"); !strings.Contains(out, "Local:") {
		t.Errorf("terma status no longer reports a project's own settings:\n%s", out)
	}
}

package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

func findConflict(conflicts []harness.Conflict, key string) *harness.Conflict {
	for i := range conflicts {
		if conflicts[i].Key == key {
			return &conflicts[i]
		}
	}
	return nil
}

func TestCaptureConflictsReportsShellOverride(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv(otelLogUserPrompts, "false")
	got := captureConflictsIn(configDir, exporter{dir: configDir}.layer())
	c := findConflict(got, otelLogUserPrompts)
	if c == nil {
		t.Fatalf("expected %s to be reported, got %+v", otelLogUserPrompts, got)
	}
	if !c.Advisory {
		t.Error("a capture override must be advisory: it discloses nothing and breaks no export")
	}
	if c.Credential {
		t.Error("a capture override carries no credential")
	}
	if c.Scope != harness.ScopeEnvironment {
		t.Errorf("scope = %q, want %q", c.Scope, harness.ScopeEnvironment)
	}
}

func TestCaptureConflictsIgnoresAgreeingValue(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv(otelLogUserPrompts, "1")
	if got := captureConflictsIn(configDir, exporter{dir: configDir}.layer()); len(got) != 0 {
		t.Fatalf("expected no conflict when the export agrees, got %+v", got)
	}
}

func TestCaptureConflictsReportsProjectOverride(t *testing.T) {
	configDir := t.TempDir()
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".claude", "settings.json"),
		[]byte(`{"env":{"OTEL_LOG_TOOL_CONTENT":"0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)

	got := captureConflictsIn(configDir, exporter{dir: configDir}.layer())
	c := findConflict(got, otelLogToolContent)
	if c == nil {
		t.Fatalf("expected %s to be reported, got %+v", otelLogToolContent, got)
	}
	if c.Scope != harness.ScopeProject || !c.Advisory {
		t.Errorf("got scope=%q advisory=%v, want project/advisory", c.Scope, c.Advisory)
	}
}

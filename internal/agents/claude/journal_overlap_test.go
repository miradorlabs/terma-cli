package claude

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func TestDisconnectKeepsTheDeletionOfAKeyClearedThenInstalled(t *testing.T) {
	c, path := claudeIn(t, `{"env":{"`+claudeEnhancedTelemetry+`":"orig"}}`)
	noTraces := fullExporter()
	noTraces.Signals = []harness.Signal{harness.SignalLogs, harness.SignalMetrics}
	if err := c.Connect(noTraces, true); err != nil {
		t.Fatalf("first Connect: %v", err)
	}
	if _, ok := envOf(t, path)[claudeEnhancedTelemetry]; ok {
		t.Fatal("the first connect kept the key it does not render")
	}
	if err := c.Connect(fullExporter(), true); err != nil {
		t.Fatalf("second Connect: %v", err)
	}
	if got := envOf(t, path)[claudeEnhancedTelemetry]; got != "1" {
		t.Fatalf("%s = %q after the second connect, want 1", claudeEnhancedTelemetry, got)
	}

	s, err := loadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	delete(s.env, claudeEnhancedTelemetry)
	if err := s.save(true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if got, ok := envIfAny(t, path)[claudeEnhancedTelemetry]; ok {
		t.Fatalf("disconnect wrote %s=%q over the user's deletion", claudeEnhancedTelemetry, got)
	}
}

func TestDisconnectRestoresAKeyClearedThenInstalled(t *testing.T) {
	c, path := claudeIn(t, `{"env":{"`+claudeEnhancedTelemetry+`":"orig"}}`)
	noTraces := fullExporter()
	noTraces.Signals = []harness.Signal{harness.SignalLogs, harness.SignalMetrics}
	if err := c.Connect(noTraces, true); err != nil {
		t.Fatalf("first Connect: %v", err)
	}
	if err := c.Connect(fullExporter(), true); err != nil {
		t.Fatalf("second Connect: %v", err)
	}
	if _, err := c.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	if got := envOf(t, path)[claudeEnhancedTelemetry]; got != "orig" {
		t.Fatalf("%s = %q after a clean disconnect, want orig", claudeEnhancedTelemetry, got)
	}
	if j, err := harness.LoadJournal(c.dir, name, path); err != nil || j != nil {
		t.Fatalf("journal after a clean disconnect = %+v, %v; want none", j, err)
	}
}

func TestUnconfigureKeepsTheDeletionOfAReplacedHelper(t *testing.T) {
	a, path := relayAgentIn(t, `{"otelHeadersHelper":"my-helper.sh"}`)
	configure(t, a, "linux", relayTerma)
	if got := readJSON(t, path)[claudeOtelHeadersHelper]; got != relayAuthHeaderCommand(relayTerma) {
		t.Fatalf("otelHeadersHelper = %v, want terma's helper", got)
	}

	doc := readJSON(t, path)
	delete(doc, claudeOtelHeadersHelper)
	data, err := hookmgr.MarshalJSON(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	unconfigure(t, a)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return
	}
	if got, ok := readJSON(t, path)[claudeOtelHeadersHelper]; ok {
		t.Fatalf("teardown wrote otelHeadersHelper = %v over the user's deletion", got)
	}
}

func envIfAny(t *testing.T, path string) map[string]string {
	t.Helper()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return envOf(t, path)
}

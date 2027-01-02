package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestTeardownSaysWhenItCannotCountWhatIsWaiting(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the file stays readable here")
	}
	for name, unreadable := range map[string]func(stateDir string) string{
		"hook events": func(stateDir string) string { return filepath.Join(stateDir, spool.Dir, spool.EventsFile) },
		"records":     func(stateDir string) string { return filepath.Join(claim.Dir(stateDir), relay.OutboxDir, "a") },
	} {
		t.Run(name, func(t *testing.T) {
			_, _, stateDir, _ := nateTestEnvironment(t)
			put(t, filepath.Join(stateDir, config.StateFormatFile), "1\n")
			put(t, filepath.Join(stateDir, spool.Dir, spool.EventsFile), "{}\n")
			put(t, filepath.Join(claim.Dir(stateDir), relay.OutboxDir, "a", "00000000000000000001-000001-logs-4.pb"), "{}\n")
			path := unreadable(stateDir)
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
			out, err := runTerma(t, "teardown")
			if err == nil || !strings.Contains(out, "Not sent yet: ") || !strings.Contains(out, "could not be read, so there may be more") {
				t.Fatalf("teardown = %v, and did not say the count is incomplete:\n%s", err, out)
			}
		})
	}
}

func TestTeardownSaysWhatWasNotSent(t *testing.T) {
	_, _, stateDir, _ := nateTestEnvironment(t)
	outbox := filepath.Join(claim.Dir(stateDir), relay.OutboxDir)
	project := filepath.Join(outbox, ".projects", "@acct", "enrollment", "tool")
	put(t, filepath.Join(stateDir, config.StateFormatFile), "1\n")
	put(t, filepath.Join(stateDir, spool.Dir, spool.EventsFile), "{}\n{}\n{}\n")
	put(t, filepath.Join(project, "00000000000000000001-000001-logs-4.pb"), "{}\n")
	put(t, filepath.Join(project, "00000000000000000002-000002-traces-2.pb"), "{}\n")
	put(t, filepath.Join(outbox, ".dead", "00000000000000000003-000003-logs-9.pb"), "{}\n")

	out, err := runTerma(t, "teardown")
	if err == nil {
		t.Fatal("teardown went on without a confirmation")
	}
	if !strings.Contains(out, "Not sent yet: 3 hook events and 6 telemetry records.") || !strings.Contains(out, "terma doctor") {
		t.Fatalf("teardown did not say what is waiting before asking:\n%s", out)
	}
	out, err = runTerma(t, "teardown", "--yes")
	if err != nil {
		t.Fatalf("teardown: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Not sent yet: 3 hook events and 6 telemetry records.") ||
		!strings.Contains(out, "Deleted 3 hook events and 6 telemetry records that had not been sent.") {
		t.Fatalf("teardown --yes did not say what it deleted:\n%s", out)
	}
	out, err = runTerma(t, "teardown", "--yes")
	if err != nil || strings.Contains(out, "sent") {
		t.Fatalf("a second teardown with nothing waiting = %v:\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(stateDir, spool.Dir)); !os.IsNotExist(err) {
		t.Errorf("teardown left the spool folder: %v", err)
	}
}

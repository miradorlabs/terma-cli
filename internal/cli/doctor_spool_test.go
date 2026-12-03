package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestDoctorFailsWhenTheSpoolCannotBeWritten(t *testing.T) {
	userSandbox(t)
	markReady(t, testApp.stateDir)
	spoolDir := filepath.Join(testApp.stateDir, spool.Dir)
	if err := os.MkdirAll(spoolDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(spoolDir, spool.EventsFile), 0o700); err != nil {
		t.Fatal(err)
	}

	out, err := runTerma(t, "doctor")
	if err == nil {
		t.Fatalf("doctor must fail on a spool it cannot write:\n%s", out)
	}
	if !strings.Contains(out, "events cannot be written to the spool") {
		t.Fatalf("doctor should name the write failure, not the queue depth:\n%s", out)
	}
}

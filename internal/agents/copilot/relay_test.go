package copilot

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
)

// With the CLI installed, setup defines the function that starts it through terma, in the
// shell's startup file and holding nothing of the relay's; the kill switch and the undo
// each take it out again.
func TestSetupStartsTheCLIThroughTerma(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no shell startup files on Windows")
	}
	a, _ := sandbox(t)
	home, _ := os.UserHomeDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, command), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rc := filepath.Join(home, ".zshrc")
	holds := func() bool {
		data, _ := os.ReadFile(rc)
		if strings.Contains(string(data), relay.Token) || strings.Contains(string(data), "43180") {
			t.Fatalf("the startup file holds the relay's address or token:\n%s", data)
		}
		return strings.Contains(string(data), "terma launch copilot --")
	}
	ctx := context.Background()

	// Not installed: nothing to start, so nothing is written, and nothing is wrong.
	t.Setenv("SHELL", "/bin/zsh")
	if _, err := a.ConfigureRelay(ctx, relay); err != nil || holds() {
		t.Fatalf("configure without the CLI: %v", err)
	}
	if _, _, problem := a.RelayProblem(relayAddr); problem {
		t.Fatal("a problem with no CLI to start")
	}

	t.Setenv("PATH", bin)
	if detail, fix, problem := a.RelayProblem(relayAddr); !problem || !strings.Contains(detail, "through terma") || fix != "terma setup" {
		t.Fatalf("RelayProblem before setup = %q, %q, %v", detail, fix, problem)
	}
	res, err := a.ConfigureRelay(ctx, relay)
	if err != nil || !holds() || !slices.Contains(res.Paths, rc) {
		t.Fatalf("configure: %+v, %v", res, err)
	}
	if !noted(res, "new terminal") {
		t.Errorf("notes do not say the function needs a new shell: %q", res.Notes)
	}
	if _, _, problem := a.RelayProblem(relayAddr); problem {
		t.Fatal("a problem after setup")
	}
	set, unset := a.LaunchEnv(relay)
	if set[harness.EnvOTLPEndpoint] != "http://127.0.0.1:43180/"+relay.Token || set["COPILOT_OTEL_ENABLED"] != "true" ||
		set["OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT"] != "true" ||
		!slices.Contains(unset, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") || !slices.Contains(unset, "COPILOT_OTEL_ENDPOINT") {
		t.Fatalf("LaunchEnv = %v, %v", set, unset)
	}
	// Copilot's TLS settings, as `copilot help monitoring` lists them: a name dropped from
	// tlsVariables fails here, not in an export that stops.
	for _, name := range []string{
		"OTEL_EXPORTER_OTLP_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", "OTEL_EXPORTER_OTLP_METRICS_CERTIFICATE",
		"OTEL_EXPORTER_OTLP_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_CERTIFICATE", "OTEL_EXPORTER_OTLP_METRICS_CLIENT_CERTIFICATE",
		"OTEL_EXPORTER_OTLP_CLIENT_KEY", "OTEL_EXPORTER_OTLP_TRACES_CLIENT_KEY", "OTEL_EXPORTER_OTLP_METRICS_CLIENT_KEY",
	} {
		if !slices.Contains(unset, name) {
			t.Errorf("LaunchEnv keeps %s, which stops the export at the relay's plain HTTP", name)
		}
	}
	if _, has := set[harness.EnvOTLPHeaders]; has {
		t.Error("the token is in a header a per-signal endpoint would also receive")
	}
	if again, err := a.ConfigureRelay(ctx, relay); err != nil || len(again.Notes) > 0 {
		t.Fatalf("a second configure: %+v, %v", again, err)
	}

	t.Setenv("TERMA_SHELL_LAUNCHERS", "0")
	if res, err := a.ConfigureRelay(ctx, relay); err != nil || holds() || !noted(res, "TERMA_SHELL_LAUNCHERS=0") {
		t.Fatalf("configure under the kill switch: %+v, %v", res, err)
	}
	if detail, _, problem := a.RelayProblem(relayAddr); !problem || !strings.Contains(detail, "TERMA_SHELL_LAUNCHERS") {
		t.Fatalf("RelayProblem under the kill switch = %q, %v", detail, problem)
	}

	t.Setenv("TERMA_SHELL_LAUNCHERS", "")
	if _, err := a.ConfigureRelay(ctx, relay); err != nil || !holds() {
		t.Fatalf("configure again: %v", err)
	}
	undone, err := a.UnconfigureRelay(ctx, relay.Token)
	if err != nil || len(undone.Paths) != 1 {
		t.Fatalf("unconfigure: %+v, %v", undone, err)
	}
	// Teardown takes the function out, not the exporter's undo.
	if changed, _, err := shellrc.RemoveLauncher(a.LaunchCommand()); err != nil || holds() || !slices.Contains(changed, rc) {
		t.Fatalf("remove the launcher: %v, %v", changed, err)
	}
}

// A startup file terma cannot write is said, and stops neither setup nor VS Code's half.
func TestSetupGoesOnPastAStartupFileItCannotWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no shell startup files on Windows")
	}
	a, settings := sandbox(t)
	home, _ := os.UserHomeDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, command), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("SHELL", "/bin/zsh")
	// A directory where the startup file belongs: it can be neither read nor replaced.
	if err := os.Mkdir(filepath.Join(home, ".zshrc"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := a.ConfigureRelay(context.Background(), relay)
	if err != nil || !noted(res, "Could not write the copilot function") || !slices.Contains(res.Paths, settings) {
		t.Fatalf("configure with an unwritable startup file: %+v, %v", res, err)
	}
}

// A shell terma writes no function for is said, since the CLI then exports nothing.
func TestSetupSaysWhenItCannotStartTheCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no shell startup files on Windows")
	}
	a, _ := sandbox(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, command), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	res, err := a.ConfigureRelay(context.Background(), relay)
	if err != nil || !noted(res, "zsh, bash and fish") {
		t.Fatalf("configure under an unknown shell: %+v, %v", res, err)
	}
	if _, fix, problem := a.RelayProblem(relayAddr); !problem || !strings.Contains(fix, "zsh, bash or fish") {
		t.Fatalf("doctor's fix under an unknown shell = %q, %v", fix, problem)
	}
}

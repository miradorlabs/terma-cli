//go:build unix

package omp

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestAReadOnlyEnvLeavesTheExtensionWritten(t *testing.T) {
	a, env := ompIn(t)
	write(t, env, "A=1\n", 0o444)
	res, err := a.ConfigureRelay(context.Background(), relayConfig())
	ros, ok := config.ReadOnlyErrors(err)
	if !ok || len(ros) != 1 || ros[0].Path != env {
		t.Fatalf("configure = %+v, %v; want the read-only .env reported", res, err)
	}
	ext := filepath.Join(filepath.Dir(env), extensionPath)
	if !slices.Contains(res.Paths, ext) || slices.Contains(res.Paths, env) {
		t.Fatalf("paths %v: want the extension and not the .env", res.Paths)
	}
	if _, err := os.Stat(ext); err != nil {
		t.Fatalf("the extension was not written: %v", err)
	}
	if read(t, env) != "A=1\n" {
		t.Fatal("the read-only .env changed")
	}
	if err := os.Chmod(env, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ext, 0o444); err != nil {
		t.Fatal(err)
	}
	res, err = a.UnconfigureRelay(context.Background(), relayToken)
	ros, ok = config.ReadOnlyErrors(err)
	if !ok || len(ros) != 1 || ros[0].Path != ext {
		t.Fatalf("unconfigure = %+v, %v; want the read-only extension reported", res, err)
	}
	if _, err := os.Stat(ext); err != nil {
		t.Fatal("the read-only extension was removed")
	}
}

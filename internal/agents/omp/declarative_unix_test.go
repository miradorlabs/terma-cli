//go:build unix

package omp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestSetupLeavesThePrintedExtensionAlone(t *testing.T) {
	a, _ := ompIn(t)
	t.Setenv("PATH", filepath.Dir(testTerma)+string(os.PathListSeparator)+os.Getenv("PATH"))
	c, err := Agent{}.DeclarativeConfig(agents.DeclarativeRequest{Terma: filepath.Base(testTerma), Endpoint: "http://127.0.0.1:43180"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := ompAgentDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, extensionPath)
	write(t, path, c.Files[0].Content, 0o444)
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	if read(t, path) != c.Files[0].Content {
		t.Fatal("setup rewrote the printed extension")
	}
	if detail, _, problem := a.RelayProblem("127.0.0.1:43180"); problem {
		t.Fatalf("doctor reports %q for the printed extension", detail)
	}
}

func TestSetupRepairsAGroupWritableExtension(t *testing.T) {
	a, _ := ompIn(t)
	t.Setenv("PATH", filepath.Dir(testTerma)+string(os.PathListSeparator)+os.Getenv("PATH"))
	c, err := Agent{}.DeclarativeConfig(agents.DeclarativeRequest{Terma: filepath.Base(testTerma), Endpoint: "http://127.0.0.1:43180"})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := ompAgentDir()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, extensionPath)
	write(t, path, c.Files[0].Content, 0o664)
	if err := os.Chmod(path, 0o664); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ConfigureRelay(context.Background(), relayConfig()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("a group-writable extension was left %v", info.Mode())
	}
	if read(t, path) != c.Files[0].Content {
		t.Fatal("repairing the mode rewrote the printed extension")
	}
}

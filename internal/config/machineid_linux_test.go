package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadFirstMachineIDFile(t *testing.T) {
	dir := t.TempDir()
	primary := filepath.Join(dir, "machine-id")
	fallback := filepath.Join(dir, "dbus-machine-id")

	if got := readFirstMachineIDFile(primary, fallback); got != "" {
		t.Fatalf("missing files = %q, want empty", got)
	}

	if err := os.WriteFile(fallback, []byte("ABCDEF0123456789ABCDEF0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readFirstMachineIDFile(primary, fallback); got != "abcdef0123456789abcdef0123456789" {
		t.Fatalf("fallback when primary missing = %q", got)
	}

	if err := os.WriteFile(primary, []byte("uninitialized\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readFirstMachineIDFile(primary, fallback); got != "abcdef0123456789abcdef0123456789" {
		t.Fatalf("fallback when primary uninitialized = %q", got)
	}

	if err := os.WriteFile(primary, []byte("11223344556677889900aabbccddeeff\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readFirstMachineIDFile(primary, fallback); got != "11223344556677889900aabbccddeeff" {
		t.Fatalf("primary present = %q", got)
	}
}

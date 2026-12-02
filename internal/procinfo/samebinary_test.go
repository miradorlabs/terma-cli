package procinfo

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSameBinaryAndRunnable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks and PATH lookup of extensionless files differ on Windows")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "terma-target")
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(bin, "terma")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Chdir(dir)

	same := []struct{ a, b string }{
		{target, link},
		{"terma", target},
		{link, "terma"},
	}
	for _, c := range same {
		if !SameBinary(c.a, c.b) {
			t.Errorf("SameBinary(%q, %q) = false, want true", c.a, c.b)
		}
	}
	differ := []struct{ a, b string }{
		{target, other},
		{"./terma-target", target},
		{"terma-target", target},
		{"", target},
		{"missing", target},
		{filepath.Join(dir, "gone"), filepath.Join(dir, "gone")},
	}
	for _, c := range differ {
		if SameBinary(c.a, c.b) {
			t.Errorf("SameBinary(%q, %q) = true, want false", c.a, c.b)
		}
	}

	for _, p := range []string{target, link, "terma"} {
		if !Runnable(p) {
			t.Errorf("Runnable(%q) = false, want true", p)
		}
	}
	for _, p := range []string{"", plain, dir, "./terma-target", "terma-target", "missing", filepath.Join(dir, "gone")} {
		if Runnable(p) {
			t.Errorf("Runnable(%q) = true, want false", p)
		}
	}
}

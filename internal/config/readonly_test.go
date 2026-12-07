package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestPathReadOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writable := filepath.Join(dir, "writable.json")
	locked := filepath.Join(dir, "locked.json")
	for _, p := range []string{writable, locked} {
		if err := os.WriteFile(p, []byte(`{"a":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(locked, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o644) })
	before := dirNames(t, dir)
	for _, tc := range []struct {
		name string
		path string
		want bool
	}{
		{"empty", "", false},
		{"writable file", writable, false},
		{"read-only file", locked, true},
		{"missing file", filepath.Join(dir, "missing.json"), false},
		{"missing file in a missing directory", filepath.Join(dir, "sub", "missing.json"), false},
	} {
		if got := PathReadOnly(tc.path); got != tc.want {
			t.Errorf("%s: PathReadOnly(%q) = %v, want %v", tc.name, tc.path, got, tc.want)
		}
	}
	if after := dirNames(t, dir); !slices.Equal(before, after) {
		t.Fatalf("PathReadOnly changed the directory: %q -> %q", before, after)
	}
	for _, p := range []string{writable, locked} {
		if data, err := os.ReadFile(p); err != nil || string(data) != `{"a":1}` {
			t.Fatalf("PathReadOnly changed %s: %q %v", p, data, err)
		}
	}
	if info, err := os.Stat(writable); err != nil || info.Mode().Perm()&0o200 == 0 {
		t.Fatalf("PathReadOnly changed the writable file's mode: %v %v", info.Mode(), err)
	}
}

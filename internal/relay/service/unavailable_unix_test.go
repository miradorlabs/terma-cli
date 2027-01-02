//go:build unix

package service

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystemdRunsNeedsTheCommandAndABootedSystem(t *testing.T) {
	bin, booted := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin)
	if systemdRuns(booted) {
		t.Error("no systemctl on PATH, yet systemd runs")
	}
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if systemdRuns(filepath.Join(booted, "missing")) {
		t.Error("the system was not booted with systemd, yet it runs")
	}
	if !systemdRuns(booted) {
		t.Error("systemd is there and does not run")
	}
}

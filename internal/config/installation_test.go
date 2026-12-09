package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stubMachineID(t *testing.T, fn func() string) {
	t.Helper()
	prev := readMachineID
	readMachineID = fn
	t.Cleanup(func() { readMachineID = prev })
}

func TestInstallationIDIsStoredOnlyWhenKept(t *testing.T) {
	stubMachineID(t, func() string { return "test-machine-id-keep" })
	dir := t.TempDir()
	id, err := PendingInstallationID(dir)
	if err != nil || !installationIDPattern.MatchString(id) {
		t.Fatalf("PendingInstallationID = %q, %v", id, err)
	}
	if _, err := os.Stat(filepath.Join(dir, installationIDFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a pending installation id was written: %v", err)
	}
	if err := KeepInstallationID(dir, id); err != nil {
		t.Fatal(err)
	}
	if again, err := PendingInstallationID(dir); err != nil || again != id {
		t.Fatalf("PendingInstallationID after keeping = %q, %v; want %q", again, err, id)
	}
	other, _ := newUUID()
	if err := KeepInstallationID(dir, other); !errors.Is(err, ErrInstallationChanged) {
		t.Fatalf("keeping a second id = %v, want ErrInstallationChanged", err)
	}
	if StoredInstallationID(dir) != id {
		t.Fatalf("the stored id changed to %q", StoredInstallationID(dir))
	}
}

func TestInstallationIDDerivesDeterministicUUIDv5AcrossConfigWipes(t *testing.T) {
	stubMachineID(t, func() string { return "A1B2C3D4-E5F6-7890-ABCD-EF1234567890" })
	dir := filepath.Join(t.TempDir(), "config")
	id, err := PendingInstallationID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 36 || id != strings.ToLower(id) || !installationIDPattern.MatchString(id) || id[14] != '5' {
		t.Fatalf("PendingInstallationID = %q, want lowercase RFC 4122 v5 UUID", id)
	}
	if err := KeepInstallationID(dir, id); err != nil {
		t.Fatal(err)
	}
	if StoredInstallationID(dir) != id {
		t.Fatalf("StoredInstallationID = %q, want %q", StoredInstallationID(dir), id)
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	afterWipe, err := PendingInstallationID(dir)
	if err != nil || afterWipe != id {
		t.Fatalf("PendingInstallationID after wipe = %q, %v; want %q", afterWipe, err, id)
	}

	otherDir := filepath.Join(t.TempDir(), "alt-config")
	stubMachineID(t, func() string { return "  a1b2c3d4-e5f6-7890-abcd-ef1234567890\n" })
	otherID, err := PendingInstallationID(otherDir)
	if err != nil || otherID != id {
		t.Fatalf("PendingInstallationID in another dir = %q, %v; want %q", otherID, err, id)
	}
}

func TestInstallationIDDifferentMachineIDsProduceDifferentUUIDv5(t *testing.T) {
	dir := t.TempDir()
	stubMachineID(t, func() string { return "machine-alpha" })
	idA, err := PendingInstallationID(dir)
	if err != nil {
		t.Fatal(err)
	}
	stubMachineID(t, func() string { return "machine-beta" })
	idB, err := PendingInstallationID(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{idA, idB} {
		if len(id) != 36 || id != strings.ToLower(id) || !installationIDPattern.MatchString(id) || id[14] != '5' {
			t.Fatalf("derived id %q is not a valid lowercase RFC 4122 v5 UUID", id)
		}
	}
	if idA == idB {
		t.Fatalf("different machine IDs produced the same installation id %q", idA)
	}
}

func TestInstallationIDFallsBackToUUIDv4WhenMachineIDUnavailable(t *testing.T) {
	for _, raw := range []string{
		"",
		"   \n",
		"uninitialized\n",
		"00000000-0000-0000-0000-000000000000",
		"00000000000000000000000000000000",
		"ffffffff-ffff-ffff-ffff-ffffffffffff",
	} {
		stubMachineID(t, func() string { return raw })
		dir := t.TempDir()
		first, err := PendingInstallationID(dir)
		if err != nil {
			t.Fatalf("raw=%q: %v", raw, err)
		}
		second, err := PendingInstallationID(dir)
		if err != nil {
			t.Fatalf("raw=%q: %v", raw, err)
		}
		for _, id := range []string{first, second} {
			if len(id) != 36 || id != strings.ToLower(id) || !installationIDPattern.MatchString(id) || id[14] != '4' {
				t.Fatalf("raw=%q: fallback id %q is not a valid lowercase RFC 4122 v4 UUID", raw, id)
			}
		}
		if first == second {
			t.Fatalf("raw=%q: fallback UUID v4 repeated %q", raw, first)
		}
	}
}

func TestInstallationIDPreservesExistingValidFileAndReplacesInvalid(t *testing.T) {
	stubMachineID(t, func() string { return "stable-machine-id" })
	dir := t.TempDir()
	existingV4, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(InstallationIDPath(dir), []byte(existingV4+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := PendingInstallationID(dir)
	if err != nil || got != existingV4 {
		t.Fatalf("PendingInstallationID = %q, %v; want existing v4 %q", got, err, existingV4)
	}
	if err := KeepInstallationID(dir, got); err != nil {
		t.Fatalf("KeepInstallationID(existing): %v", err)
	}
	if StoredInstallationID(dir) != existingV4 {
		t.Fatalf("StoredInstallationID = %q, want %q", StoredInstallationID(dir), existingV4)
	}

	corruptDir := t.TempDir()
	if err := os.WriteFile(InstallationIDPath(corruptDir), []byte("not-a-uuid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	derived, err := PendingInstallationID(corruptDir)
	if err != nil || !installationIDPattern.MatchString(derived) || derived[14] != '5' {
		t.Fatalf("PendingInstallationID on invalid file = %q, %v; want derived v5", derived, err)
	}
	if err := KeepInstallationID(corruptDir, derived); err != nil {
		t.Fatalf("KeepInstallationID replacing invalid file: %v", err)
	}
	if StoredInstallationID(corruptDir) != derived {
		t.Fatalf("StoredInstallationID = %q, want %q", StoredInstallationID(corruptDir), derived)
	}
}

func TestUUIDv5MatchesRFC4122Vector(t *testing.T) {
	dnsNamespace := [16]byte{
		0x6b, 0xa7, 0xb8, 0x10,
		0x9d, 0xad,
		0x11, 0xd1,
		0x80, 0xb4,
		0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
	}
	got := uuidV5(dnsNamespace, "python.org")
	const want = "886313e1-3b8a-5372-9b90-0c9aee199e5d"
	if got != want {
		t.Fatalf("uuidV5(DNS, python.org) = %q, want %q", got, want)
	}
}

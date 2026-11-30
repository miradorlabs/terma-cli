//go:build unix

package keystore

import (
	"os"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestAFailedSaveKeepsTheKeyItem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := Set(dir, "proj-1", testKey, Hosts{}); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := Relocate(dir); err == nil {
		t.Fatal("the save into a read-only directory succeeded")
	}
	if _, err := secret.Get(dir, projectItem("proj-1")); err != nil {
		t.Fatalf("the keychain item went before keys.json held its key: %v", err)
	}
}

func TestAFailedSaveTakesBackANewKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := Set(dir, "proj-1", testKey, Hosts{}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := Set(dir, "proj-2", testKey, Hosts{}); err == nil {
		t.Fatal("the save into a read-only directory succeeded")
	}
	if _, err := secret.Get(dir, projectItem("proj-2")); err == nil {
		t.Fatal("a key no file indexes was left in the keychain")
	}
	if got, err := Get(dir, "proj-1"); err != nil || got != testKey {
		t.Fatalf("the earlier key = %q, %v", got, err)
	}
}

func TestAFailedRelocationTakesBackItsKeys(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if err := Set(dir, "proj-1", testKey, Hosts{}); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = false }); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := Relocate(dir); err == nil {
		t.Fatal("the save into a read-only directory succeeded")
	}
	if _, err := secret.Get(dir, projectItem("proj-1")); err == nil {
		t.Fatal("a keychain copy no file indexes was left behind")
	}
}

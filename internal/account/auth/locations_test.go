package auth

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestRestoreLocationsPutsEachSignInBackWhereItWas(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	t.Run("seed the file fallback", func(t *testing.T) {
		secret.RefuseForTest(t, dir, itemName("fallback"))
		if _, err := SaveCredential(dir, "fallback", sessionCredential("s-fallback")); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := SaveCredential(dir, "keychain", sessionCredential("s-keychain")); err != nil {
		t.Fatal(err)
	}
	was, err := StorageLocations(dir)
	if err != nil || !was["fallback"] || was["keychain"] || len(was) != 2 {
		t.Fatalf("StorageLocations = %v, %v", was, err)
	}

	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if err := Relocate(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveCredential(dir, "created", sessionCredential("s-created")); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = false }); err != nil {
		t.Fatal(err)
	}

	if err := RestoreLocations(dir, was, false); err != nil {
		t.Fatalf("RestoreLocations: %v", err)
	}
	for profile, inFile := range map[string]bool{"fallback": true, "keychain": false, "created": false} {
		if StoredInFile(dir, profile) != inFile {
			t.Errorf("%s: in the file = %v, want %v", profile, !inFile, inFile)
		}
		if _, err := LoadCredential(dir, profile); err != nil {
			t.Errorf("%s: unreadable after the restore: %v", profile, err)
		}
	}
}

func TestRestoreLocationsReportsASignInTheKeychainRefuses(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveCredential(dir, config.DefaultProfile, sessionCredential("s1")); err != nil {
		t.Fatal(err)
	}
	secret.RefuseForTest(t, dir, itemName(config.DefaultProfile))
	err := RestoreLocations(dir, Locations{config.DefaultProfile: false}, false)
	if err == nil || !strings.Contains(err.Error(), "plain text") {
		t.Fatalf("RestoreLocations with a refusing keychain = %v, want it reported", err)
	}
}

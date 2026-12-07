package auth

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
)

func failNextWrite(t *testing.T) {
	t.Helper()
	write := writeCredentialFile
	t.Cleanup(func() { writeCredentialFile = write })
	writeCredentialFile = func(string, []byte, os.FileMode) error {
		writeCredentialFile = write
		return errors.New("disk full")
	}
}

func signInDuringTheKeychainDelete(t *testing.T, dir string) (check func()) {
	t.Helper()
	del := deleteItem
	t.Cleanup(func() { deleteItem = del })
	deleted, raced := false, false
	deleteItem = func(d, profile string) error {
		deleteItem, deleted = del, true
		unlock, err := flock.TryLock(config.CredentialsPath(d) + ".lock")
		switch {
		case err == nil:
			unlock()
			raced = true
			if _, err := SaveCredential(d, config.DefaultProfile, sessionCredential("s2")); err != nil {
				t.Errorf("the sign-in that slipped in failed: %v", err)
			}
		case !flock.IsBusy(err):
			t.Errorf("TryLock: %v", err)
		}
		return del(d, profile)
	}
	return func() {
		t.Helper()
		if !deleted {
			t.Fatal("no keychain item was deleted")
		}
		if !raced {
			if _, err := SaveCredential(dir, config.DefaultProfile, sessionCredential("s2")); err != nil {
				t.Fatal(err)
			}
		}
		cred, err := LoadCredential(dir, config.DefaultProfile)
		if err != nil || cred.SessionID != "s2" || cred.AccessToken != "access-s2" {
			t.Fatalf("LoadCredential = %+v, %v; want the new sign-in s2 with its tokens (keychain delete ran without auth.Locked: %v)", cred, err, raced)
		}
		err = Locked(context.Background(), dir, func(tx *Tx) error { _, err := tx.Load(config.DefaultProfile); return err })
		if err != nil {
			t.Fatalf("Tx.Load = %v; want the new sign-in", err)
		}
	}
}

func TestSigningOutNeverTakesANewSignInsKeychainItem(t *testing.T) {
	dir := t.TempDir()
	if _, err := SaveCredential(dir, config.DefaultProfile, sessionCredential("s1")); err != nil {
		t.Fatal(err)
	}
	check := signInDuringTheKeychainDelete(t, dir)
	if err := DeleteCredential(dir, config.DefaultProfile); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestAFailedFirstSaveNeverTakesANewSignInsKeychainItem(t *testing.T) {
	dir := t.TempDir()
	failNextWrite(t)
	check := signInDuringTheKeychainDelete(t, dir)
	if _, err := SaveCredential(dir, config.DefaultProfile, sessionCredential("s1")); err == nil {
		t.Fatal("a save whose file write failed succeeded")
	}
	check()
}

func TestAFailedFirstUpdateNeverTakesANewSignInsKeychainItem(t *testing.T) {
	dir := t.TempDir()
	failNextWrite(t)
	check := signInDuringTheKeychainDelete(t, dir)
	if err := UpdateCredential(dir, config.DefaultProfile, sessionCredential("s1")); err == nil {
		t.Fatal("an update whose file write failed succeeded")
	}
	check()
}

func TestAFailedRelocationNeverTakesANewSignInsKeychainItem(t *testing.T) {
	dir := t.TempDir()
	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveCredential(dir, config.DefaultProfile, sessionCredential("s1")); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = false }); err != nil {
		t.Fatal(err)
	}
	failNextWrite(t)
	check := signInDuringTheKeychainDelete(t, dir)
	if err := Relocate(dir); err == nil {
		t.Fatal("a relocation whose file write failed succeeded")
	}
	check()
}

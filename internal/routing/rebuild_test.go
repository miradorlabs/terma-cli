package routing

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func writeEarlierState(t *testing.T, dir, profile, account string, teams ...Team) State {
	t.Helper()
	s := State{StateID: "earlier-state", Generation: 7, ConsentGeneration: 3, Profile: profile, Account: account}
	for _, tm := range teams {
		_, err := s.Select(tm)
		must(t, err)
	}
	path, err := StatePath(dir, profile)
	must(t, err)
	must(t, os.MkdirAll(dir+"/"+StatesDir, 0o700))
	b, err := json.Marshal(s)
	must(t, err)
	must(t, os.WriteFile(path, b, 0o600))
	return s
}

func TestEarlierStateIsHeldUntilRebuilt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := writeEarlierState(t, dir, "default", testAccount, team("acme", "acme-platform", "github.com/acme/*"), personal())

	if _, _, err := Load(dir, "default"); !errors.Is(err, ErrRebuild) {
		t.Fatalf("Load of an earlier state = %v, want ErrRebuild", err)
	}
	if _, err := Update(dir, "default", Expect{Account: testAccount}, func(*State) error { return nil }); !errors.Is(err, ErrRebuild) {
		t.Fatalf("Update of an earlier state = %v, want ErrRebuild", err)
	}
	if _, err := ReplaceCorrupt(dir, "default", bobAccount, func(*State) error { return nil }); !errors.Is(err, ErrStateExists) {
		t.Fatalf("ReplaceCorrupt overwrote an earlier state: %v", err)
	}
	got, ok, err := LoadForRebuild(dir, "default")
	if err != nil || !ok || !got.Rebuild() || got.StateID != old.StateID {
		t.Fatalf("LoadForRebuild = %+v, %v, %v", got, ok, err)
	}

	g := old.Generation
	if _, err := Replace(dir, "default", &Expect{Account: bobAccount, StateID: old.StateID, Generation: &g}, bobAccount, func(*State) error { return nil }); !errors.Is(err, ErrAccountMismatch) {
		t.Fatalf("rebuild under another account = %v, want ErrAccountMismatch", err)
	}
	stale := g - 1
	if _, err := Replace(dir, "default", &Expect{Account: testAccount, StateID: old.StateID, Generation: &stale}, testAccount, func(*State) error { return nil }); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("rebuild from a stale read = %v, want ErrStaleGeneration", err)
	}
	rebuilt, err := Replace(dir, "default", &Expect{Account: testAccount, StateID: old.StateID, Generation: &g}, testAccount, func(s *State) error {
		_, err := s.Select(personal())
		return err
	})
	must(t, err)
	if rebuilt.Format != Format || rebuilt.Generation != old.Generation+1 || rebuilt.StateID == old.StateID || rebuilt.Rebuild() {
		t.Fatalf("rebuilt state = %+v, want a new generation in format %d", rebuilt, Format)
	}
	loaded, ok, err := Load(dir, "default")
	if err != nil || !ok || len(loaded.Teams) != 1 || !loaded.Teams[0].Personal {
		t.Fatalf("Load after rebuild = %+v, %v, %v", loaded, ok, err)
	}
	if _, err := Update(dir, "default", loaded.Expect(), func(s *State) error { s.Format = 0; return nil }); err == nil {
		t.Fatal("Update allowed the format to change")
	}
}

func TestEarlierServerKeyStateStillLoads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeEarlierState(t, dir, "srv", "no_person", team("acme", "acme-platform", "github.com/acme/*"))
	if _, ok, err := Load(dir, "srv"); err != nil || !ok {
		t.Fatalf("Load of an earlier server-key state = %v, %v", ok, err)
	}
	if _, err := Update(dir, "srv", Expect{Account: "no_person"}, func(s *State) error { s.Teams[0].LastError = Transient; return nil }); err != nil {
		t.Fatalf("Update of an earlier server-key state: %v", err)
	}
}

func TestEarlierStateCanBeDeleted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := writeEarlierState(t, dir, "default", testAccount, personal())
	if err := Delete(dir, "default", old.Expect()); err != nil {
		t.Fatalf("Delete of an earlier state: %v", err)
	}
}

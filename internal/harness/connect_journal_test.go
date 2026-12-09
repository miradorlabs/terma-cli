package harness

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func disconnectAfter(t *testing.T, j *Journal, env map[string]string) (map[string]string, *Journal) {
	t.Helper()
	out := maps.Clone(env)
	_, remaining := j.Apply(out)
	return out, remaining
}

func TestJournalReinstalledClearedKeyKeepsUserDeletion(t *testing.T) {
	t.Parallel()
	first := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{"A": "terma"}, map[string]string{"K": "orig"}, nil, nil)
	second := NewJournal("agent", "/cfg", map[string]string{"A": "terma"}, map[string]string{"A": "terma", "K": "terma"}, nil, nil, first)

	if _, both := second.Cleared["K"]; both {
		t.Fatalf("K is both installed and cleared: %+v", second)
	}
	env, remaining := disconnectAfter(t, second, map[string]string{"A": "terma"})
	if v, ok := env["K"]; ok {
		t.Fatalf("disconnect wrote K=%q over the user's deletion", v)
	}
	if _, ok := remaining.Installed["K"]; !ok {
		t.Fatalf("the user-deleted key left the journal: %+v", remaining)
	}

	env, remaining = disconnectAfter(t, second, map[string]string{"A": "terma", "K": "terma"})
	if !maps.Equal(env, map[string]string{"K": "orig"}) || !remaining.Empty() {
		t.Fatalf("clean disconnect = %v, remaining %+v; want K=orig and an empty journal", env, remaining)
	}
}

func TestJournalClearedAndInstalledInOneConnectKeepsUserDeletion(t *testing.T) {
	t.Parallel()
	j := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{"K": "terma"}, map[string]string{"K": "orig"}, nil, nil)

	env, _ := disconnectAfter(t, j, map[string]string{})
	if v, ok := env["K"]; ok {
		t.Fatalf("disconnect wrote K=%q over the user's deletion", v)
	}
	env, remaining := disconnectAfter(t, j, map[string]string{"K": "terma"})
	if !maps.Equal(env, map[string]string{"K": "orig"}) || !remaining.Empty() {
		t.Fatalf("clean disconnect = %v, remaining %+v; want K=orig", env, remaining)
	}
}

func TestJournalUserValueReaddedBeforeReinstallWins(t *testing.T) {
	t.Parallel()
	first := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{}, map[string]string{"K": "orig"}, nil, nil)
	second := NewJournal("agent", "/cfg", map[string]string{"K": "mine"}, map[string]string{"K": "terma"}, nil, nil, first)

	env, remaining := disconnectAfter(t, second, map[string]string{"K": "terma"})
	if !maps.Equal(env, map[string]string{"K": "mine"}) || !remaining.Empty() {
		t.Fatalf("clean disconnect = %v, remaining %+v; want the value from just before the reconnect", env, remaining)
	}
}

func TestJournalClearingTermasOwnValueRestoresOriginal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		orig map[string]string
	}{
		{"original value", map[string]string{"K": "orig"}},
		{"originally absent", map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first := NewJournal("agent", "/cfg", tc.orig, map[string]string{"K": "terma"}, nil, nil, nil)
			second := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{}, map[string]string{"K": "terma"}, nil, first)

			if _, both := second.Installed["K"]; both {
				t.Fatalf("K is both installed and cleared: %+v", second)
			}
			env, remaining := disconnectAfter(t, second, map[string]string{})
			if !maps.Equal(env, tc.orig) || !remaining.Empty() {
				t.Fatalf("clean disconnect = %v, remaining %+v; want %v", env, remaining, tc.orig)
			}
		})
	}
}

func TestJournalClearingAUserEditOfAnInstalledKey(t *testing.T) {
	t.Parallel()
	first := NewJournal("agent", "/cfg", map[string]string{"K": "orig"}, map[string]string{"K": "terma"}, nil, nil, nil)
	second := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{}, map[string]string{"K": "mine"}, nil, first)

	env, remaining := disconnectAfter(t, second, map[string]string{})
	if !maps.Equal(env, map[string]string{"K": "mine"}) || !remaining.Empty() {
		t.Fatalf("clean disconnect = %v, remaining %+v; want the user's edit back and an empty journal", env, remaining)
	}
}

func TestLoadJournalSeparatesAnOverlappingKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := JournalPath(dir, "agent", "/cfg")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"harness":"agent","config_path":"/cfg",
		"installed":{"K":"terma","P":"terma"},"previous":{"K":null,"P":"mine"},
		"cleared":{"K":"orig","P":"old"},
		"installed_settings":{"H":"terma-helper","Q":"terma-helper"},"previous_settings":{"H":null,"Q":"mine.sh"},
		"cleared_settings":{"H":"user.sh","Q":"old.sh"}}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	j, err := LoadJournal(dir, "agent", "/cfg")
	if err != nil || j == nil {
		t.Fatalf("LoadJournal = %v, %v", j, err)
	}
	if len(j.Cleared) != 0 || len(j.ClearedSettings) != 0 {
		t.Fatalf("overlapping keys stayed cleared: %v %v", j.Cleared, j.ClearedSettings)
	}
	for key, want := range map[string]string{"K": "orig", "P": "mine"} {
		if got := j.Previous[key]; got == nil || *got != want {
			t.Errorf("Previous[%s] = %v, want %q", key, got, want)
		}
	}
	for key, want := range map[string]string{"H": "user.sh", "Q": "mine.sh"} {
		if got := j.PreviousSettings[key]; got == nil || *got != want {
			t.Errorf("PreviousSettings[%s] = %v, want %q", key, got, want)
		}
	}

	env, _ := disconnectAfter(t, j, map[string]string{"P": "terma"})
	if !maps.Equal(env, map[string]string{"P": "mine"}) {
		t.Fatalf("disconnect after a user deleted K = %v, want K left deleted", env)
	}
}

func TestSaveSeparatesAnInstalledSettingThatWasCleared(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	j := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{}, nil, map[string]string{"H": "user.sh"}, nil)
	j.InstalledSettings["H"] = "terma-helper"
	j.PreviousSettings["H"] = nil
	if err := j.Save(dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(JournalPath(dir, "agent", "/cfg"))
	if err != nil {
		t.Fatal(err)
	}
	var loaded Journal
	if err := json.Unmarshal(data, &loaded); err != nil {
		t.Fatal(err)
	}
	if _, both := loaded.ClearedSettings["H"]; both {
		t.Fatalf("H is both installed and cleared: %+v", loaded)
	}
	if got := loaded.PreviousSettings["H"]; got == nil || *got != "user.sh" {
		t.Fatalf("PreviousSettings[H] = %v, want user.sh", got)
	}
}

func TestReinstallDropsAClearedSettingOfACarriedInstall(t *testing.T) {
	t.Parallel()
	first := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{}, nil, nil, nil)
	first.InstalledSettings["H"] = "terma-helper"
	first.PreviousSettings["H"] = CloneString(new("orig.sh"))

	own := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{}, nil, map[string]string{"H": "terma-helper"}, first)
	if _, ok := own.InstalledSettings["H"]; ok || own.ClearedSettings["H"] != "orig.sh" {
		t.Fatalf("clearing terma's own helper = installed %v cleared %v, want orig.sh cleared only", own.InstalledSettings, own.ClearedSettings)
	}

	edited := NewJournal("agent", "/cfg", map[string]string{}, map[string]string{}, nil, map[string]string{"H": "mine.sh"}, first)
	if _, ok := edited.InstalledSettings["H"]; ok || edited.ClearedSettings["H"] != "mine.sh" {
		t.Fatalf("clearing a user helper = installed %v cleared %v, want mine.sh cleared only", edited.InstalledSettings, edited.ClearedSettings)
	}
}

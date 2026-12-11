package t3state

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func createTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	schema := `
	CREATE TABLE orchestration_v2_projection_provider_threads (
		provider_thread_id TEXT PRIMARY KEY,
		thread_id TEXT,
		updated_at TEXT NOT NULL,
		payload_json TEXT NOT NULL
	);
	CREATE TABLE orchestration_v2_projection_threads (
		thread_id TEXT PRIMARY KEY,
		title TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		deleted_at TEXT
	);`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestReadTitleResolvesNativeIDAndIgnoresDeletedOrMalformed(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "userdata", stateDBName)
	db := createTestDB(t, dbPath)
	_, err := db.Exec(`
		INSERT INTO orchestration_v2_projection_threads (thread_id, title, updated_at, deleted_at) VALUES
			('t-1', '  Fix Session Titles  ', '2026-12-11T15:55:38.337Z', NULL),
			('t-2', 'Deleted Thread', '2026-12-11T16:00:00Z', '2026-12-11T16:01:00Z'),
			('t-3', '   ', '2026-12-11T16:00:00Z', NULL);
		INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, updated_at, payload_json) VALUES
			('pt-bad', 't-1', '2026-12-11T15:00:00Z', '{not json'),
			('pt-1', 't-1', '2026-12-11T15:55:38.337Z', '{"nativeThreadRef":{"nativeId":"native-1"}}'),
			('pt-2', 't-2', '2026-12-11T16:00:00Z', '{"nativeThreadRef":{"nativeId":"native-2"}}'),
			('pt-3', 't-3', '2026-12-11T16:00:00Z', '{"nativeThreadRef":{"nativeId":"native-3"}}');
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	got, found, err := ReadTitle(context.Background(), dbPath, "native-1")
	if err != nil || !found {
		t.Fatalf("ReadTitle(native-1) = (%+v, %v, %v), want found", got, found, err)
	}
	wantAt := time.Date(2026, 12, 11, 15, 55, 38, 337_000_000, time.UTC)
	if got.Text != "Fix Session Titles" || !got.UpdatedAt.Equal(wantAt) {
		t.Fatalf("got = %+v, want text %q at %v", got, "Fix Session Titles", wantAt)
	}

	for _, id := range []string{"native-2", "native-3", "missing"} {
		if got, found, err := ReadTitle(context.Background(), dbPath, id); err != nil || found {
			t.Errorf("ReadTitle(%q) = (%+v, %v, %v), want not found", id, got, found, err)
		}
	}
}

func TestReadTitleMissingFileOrTables(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, found, err := ReadTitle(context.Background(), filepath.Join(dir, "absent.sqlite"), "id-1"); err != nil || found {
		t.Fatalf("missing file = (%v, %v), want (false, nil)", found, err)
	}
	otherDB := filepath.Join(dir, "other.sqlite")
	db, err := sql.Open("sqlite", otherDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE unrelated (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, found, err := ReadTitle(context.Background(), otherDB, "id-1"); err != nil || found {
		t.Fatalf("unrelated schema = (%v, %v), want (false, nil)", found, err)
	}
}

func TestDBPathFromProviderPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	appData := filepath.Join(root, ".t3", "userdata", "providers", "antigravity", "abc123", "antigravity-acp")
	want := filepath.Join(root, ".t3", "userdata", stateDBName)
	if got := DBPathFromProviderPath(appData); got != want {
		t.Errorf("DBPathFromProviderPath = %q, want %q", got, want)
	}
	if got := DBPathFromProviderPath(filepath.Join(root, ".gemini", "antigravity")); got != "" {
		t.Errorf("non-t3 path = %q, want empty", got)
	}
}

package sqliteread

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDSNKeepsTheAuthorityEmpty(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/tmp/a b/x#y.db", "file:///tmp/a%20b/x%23y.db?"},
		{`C:\Users\a b\x.db`, "file:///C:/Users/a%20b/x.db?"},
	} {
		if runtime.GOOS != "windows" && tc.path[0] != '/' {
			tc.want = "file:///C:%5CUsers%5Ca%20b%5Cx.db?"
		}
		got := DSN(tc.path, true)
		if len(got) < len(tc.want) || got[:len(tc.want)] != tc.want {
			t.Errorf("DSN(%q) = %q, want prefix %q", tc.path, got, tc.want)
		}
	}
}

func TestReadOpensAClosedDatabaseWithoutWritingBesideIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "odd #dir ?with %41 spaces")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "x.db")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"PRAGMA journal_mode=wal", "CREATE TABLE t (v TEXT)", "INSERT INTO t VALUES ('hello')"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before := names(t, dir)
	var got string
	err = Read(context.Background(), path, func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT v FROM t").Scan(&got)
	})
	if err != nil || got != "hello" {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if after := names(t, dir); !slices.Equal(before, after) {
		t.Errorf("files beside the database = %v, want %v", after, before)
	}
	if err := Read(context.Background(), filepath.Join(dir, "absent.db"), func(*sql.Tx) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("absent database: %v", err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

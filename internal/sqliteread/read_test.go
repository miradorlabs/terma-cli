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
	"time"
)

func TestDSNKeepsTheAuthorityEmpty(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/tmp/a b/x#y.db", "file:///tmp/a%20b/x%23y.db?"},
		{`C:\Users\a b\x.db`, "file:///C:/Users/a%20b/x.db?"},
	} {
		if runtime.GOOS != "windows" && tc.path[0] != '/' {
			tc.want = "file:///C:%5CUsers%5Ca%20b%5Cx.db?"
		}
		got := dsn(tc.path, true)
		if len(got) < len(tc.want) || got[:len(tc.want)] != tc.want {
			t.Errorf("dsn(%q) = %q, want prefix %q", tc.path, got, tc.want)
		}
	}
}

func TestReadOpensAClosedDatabaseWithoutWritingBesideIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "odd #dir with %41 spaces")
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

func TestReadRetryBehavior(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "retry.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t (v TEXT); INSERT INTO t VALUES ('ok')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	attempts := 0
	var got string
	err = ReadRetry(context.Background(), path, 2, time.Millisecond, func(tx *sql.Tx) error {
		attempts++
		if attempts == 1 {
			return ErrChanged
		}
		return tx.QueryRow(`SELECT v FROM t`).Scan(&got)
	})
	if err != nil || got != "ok" || attempts != 2 {
		t.Fatalf("ReadRetry transient = (%q, attempts=%d, err=%v), want ('ok', 2, nil)", got, attempts, err)
	}

	sentinel := errors.New("boom")
	attempts = 0
	err = ReadRetry(context.Background(), path, 3, time.Millisecond, func(*sql.Tx) error {
		attempts++
		return sentinel
	})
	if !errors.Is(err, sentinel) || attempts != 1 {
		t.Fatalf("ReadRetry non-retryable = (attempts=%d, err=%v), want (1, sentinel)", attempts, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	attempts = 0
	err = ReadRetry(ctx, path, 3, time.Second, func(*sql.Tx) error {
		attempts++
		cancel()
		return ErrChanged
	})
	if !errors.Is(err, context.Canceled) || attempts != 1 {
		t.Fatalf("ReadRetry canceled = (attempts=%d, err=%v), want (1, Canceled)", attempts, err)
	}

	attempts = 0
	if err := ReadRetry(context.Background(), path, -5, time.Millisecond, func(*sql.Tx) error {
		attempts++
		return nil
	}); err != nil || attempts != 1 {
		t.Fatalf("ReadRetry negative retries = (attempts=%d, err=%v), want (1, nil)", attempts, err)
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

//go:build !windows

package opencode

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	_ "modernc.org/sqlite"
)

var (
	errDBChanged    = errors.New("the OpenCode database changed while it was read")
	errDBNotRegular = errors.New("the OpenCode database is not a regular file")
)

var sidecars = []string{"-wal", "-shm", "-journal"}

var allowedTables = []string{"session_v2", "session_message", "session_part", "session", "message", "part"}

type dbSchema map[string]map[string]bool

func (s dbSchema) has(table string) bool { return s[table] != nil }

func (s dbSchema) col(table, column string) bool { return s[table][column] }

func (s dbSchema) v1() bool { return s.has("session") && s.has("message") && s.has("part") }

func (s dbSchema) v2() bool { return s.has("session_v2") && s.has("session_message") }

func dbSentinelID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return "opencode-db-" + hex.EncodeToString(sum[:8])
}

func opencodeDBPaths() ([]string, string) {
	if raw := strings.TrimSpace(os.Getenv("OPENCODE_DB")); raw != "" {
		return opencodeDBFromEnv(raw)
	}
	dir, err := opencodeDataDir()
	if err != nil {
		return nil, ""
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		return nil, dir
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ""
		}
		return nil, resolved
	}
	var out []string
	for _, ent := range entries {
		n := ent.Name()
		if !ent.Type().IsRegular() || n != "opencode.db" && (!strings.HasPrefix(n, "opencode-") || !strings.HasSuffix(n, ".db")) {
			continue
		}
		out = append(out, filepath.Join(resolved, n))
	}
	slices.Sort(out)
	return out, ""
}

func opencodeDBFromEnv(raw string) ([]string, string) {
	if raw == ":memory:" {
		return nil, ""
	}
	var candidate string
	if filepath.IsAbs(raw) {
		clean := filepath.Clean(raw)
		dir, err := filepath.EvalSymlinks(filepath.Dir(clean))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ""
		}
		if err != nil {
			return nil, clean
		}
		candidate = filepath.Join(dir, filepath.Base(clean))
	} else {
		dataDir, err := opencodeDataDir()
		if err != nil {
			return nil, ""
		}
		root, err := filepath.EvalSymlinks(dataDir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ""
		}
		if err != nil || !filepath.IsLocal(raw) {
			return nil, filepath.Join(dataDir, raw)
		}
		candidate = filepath.Join(root, raw)
		if candidate == root {
			return nil, candidate
		}
		for dir := filepath.Dir(candidate); dir != root; dir = filepath.Dir(dir) {
			fi, err := os.Lstat(dir)
			if errors.Is(err, fs.ErrNotExist) {
				return nil, ""
			}
			if err != nil || !fi.IsDir() {
				return nil, candidate
			}
		}
	}
	fi, err := os.Lstat(candidate)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, ""
	case err != nil || !fi.Mode().IsRegular():
		return nil, candidate
	}
	return []string{candidate}, ""
}

func sqliteReadOnlyDSN(absPath string, immutable bool) string {
	query := "mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(2000)"
	if immutable {
		query = "mode=ro&immutable=1&_pragma=query_only(ON)"
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(absPath), RawQuery: query}).String()
}

func statRegular(path string) (os.FileInfo, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errDBNotRegular
	}
	return fi, nil
}

func sidecarsPresent(path string) (bool, error) {
	present := false
	for _, suffix := range sidecars {
		fi, err := os.Lstat(path + suffix)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return false, err
		case !fi.Mode().IsRegular():
			return false, errDBNotRegular
		}
		present = true
	}
	return present, nil
}

func sameDB(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

func withOpenCodeDB(ctx context.Context, path string, fn func(*sql.Tx) error) error {
	pre, err := statRegular(path)
	if err != nil {
		return err
	}
	live, err := sidecarsPresent(path)
	if err != nil {
		return err
	}
	if live {
		return readLiveDB(ctx, path, pre, fn, true)
	}
	err = readClosedDB(ctx, path, pre, fn)
	if errors.Is(err, errDBChanged) {
		if pre, err = statRegular(path); err != nil {
			return err
		}
		return readLiveDB(ctx, path, pre, fn, false)
	}
	return err
}

func readClosedDB(ctx context.Context, path string, pre os.FileInfo, fn func(*sql.Tx) error) error {
	runErr := runReadTx(ctx, path, true, pre, false, fn)
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	post, err := statRegular(path)
	if err != nil {
		return err
	}
	appeared, err := sidecarsPresent(path)
	if err != nil {
		return err
	}
	if appeared || !sameDB(pre, post) || errors.Is(runErr, errDBChanged) {
		return errDBChanged
	}
	return runErr
}

func readLiveDB(ctx context.Context, path string, pre os.FileInfo, fn func(*sql.Tx) error, mayClose bool) error {
	live, err := sidecarsPresent(path)
	if err != nil {
		return err
	}
	if !live && mayClose {
		return readClosedDB(ctx, path, pre, fn)
	}
	runErr := runReadTx(ctx, path, false, pre, true, fn)
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	post, err := statRegular(path)
	if err != nil {
		return err
	}
	if !os.SameFile(pre, post) {
		return errDBChanged
	}
	return runErr
}

func runReadTx(ctx context.Context, path string, immutable bool, pre os.FileInfo, allowSidecars bool, fn func(*sql.Tx) error) (err error) {
	db, err := sql.Open("sqlite", sqliteReadOnlyDSN(path, immutable))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	defer func() {
		if cerr := db.Close(); err == nil && cerr != nil {
			err = cerr
		}
	}()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	mid, err := statRegular(path)
	if err != nil {
		return err
	}
	if !os.SameFile(pre, mid) {
		return errDBChanged
	}
	present, err := sidecarsPresent(path)
	if err != nil {
		return err
	}
	if present && !allowSidecars {
		return errDBChanged
	}
	if err := fn(tx); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	return nil
}

func detectSchema(ctx context.Context, tx *sql.Tx) (dbSchema, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_list WHERE schema = 'main' AND type = 'table' AND name IN ('session_v2','session_message','session_part','session','message','part')`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	schema := dbSchema{}
	for _, table := range allowedTables {
		if !slices.Contains(names, table) {
			continue
		}
		cols, err := tableColumns(ctx, tx, table)
		if err != nil {
			return nil, err
		}
		schema[table] = cols
	}
	return schema, nil
}

func tableColumns(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%q)", table))
	if err != nil {
		return nil, err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var (
			cid     int
			n, kind string
			notNull int
			def     sql.NullString
			pk      int
		)
		if err := rows.Scan(&cid, &n, &kind, &notNull, &def, &pk); err != nil {
			_ = rows.Close()
			return nil, err
		}
		cols[n] = true
	}
	return cols, closeRows(rows)
}

func closeRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	return err
}

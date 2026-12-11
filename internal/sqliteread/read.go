package sqliteread

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrChanged    = errors.New("the database changed while it was read")
	ErrNotRegular = errors.New("the database is not a regular file")
)

var sidecars = []string{"-wal", "-shm", "-journal"}

func dsn(absPath string, immutable bool) string {
	query := "mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(2000)"
	if immutable {
		query = "mode=ro&immutable=1&_pragma=query_only(ON)"
	}
	path := filepath.ToSlash(absPath)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: query}).String()
}

func statRegular(path string) (os.FileInfo, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, ErrNotRegular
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
			return false, ErrNotRegular
		}
		present = true
	}
	return present, nil
}

func sameDB(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

func Read(ctx context.Context, path string, fn func(*sql.Tx) error) error {
	pre, err := statRegular(path)
	if err != nil {
		return err
	}
	live, err := sidecarsPresent(path)
	if err != nil {
		return err
	}
	if live {
		return readLive(ctx, path, pre, fn, true)
	}
	err = readClosed(ctx, path, pre, fn)
	if errors.Is(err, ErrChanged) {
		if pre, err = statRegular(path); err != nil {
			return err
		}
		return readLive(ctx, path, pre, fn, false)
	}
	return err
}

func ReadRetry(ctx context.Context, path string, retries int, wait time.Duration, fn func(*sql.Tx) error) error {
	if retries < 0 {
		retries = 0
	}
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		err := Read(ctx, path, fn)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, fs.ErrNotExist):
			return err
		case ctx.Err() != nil:
			return ctx.Err()
		case !errors.Is(err, ErrChanged):
			return err
		}
		lastErr = err
	}
	return lastErr
}

func readClosed(ctx context.Context, path string, pre os.FileInfo, fn func(*sql.Tx) error) error {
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
	if appeared || !sameDB(pre, post) || errors.Is(runErr, ErrChanged) {
		return ErrChanged
	}
	return runErr
}

func readLive(ctx context.Context, path string, pre os.FileInfo, fn func(*sql.Tx) error, mayClose bool) error {
	live, err := sidecarsPresent(path)
	if err != nil {
		return err
	}
	if !live && mayClose {
		return readClosed(ctx, path, pre, fn)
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
		return ErrChanged
	}
	return runErr
}

func runReadTx(ctx context.Context, path string, immutable bool, pre os.FileInfo, allowSidecars bool, fn func(*sql.Tx) error) (err error) {
	db, err := sql.Open("sqlite", dsn(path, immutable))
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
		return ErrChanged
	}
	present, err := sidecarsPresent(path)
	if err != nil {
		return err
	}
	if present && !allowSidecars {
		return ErrChanged
	}
	if err := fn(tx); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		return err
	}
	return nil
}

func CloseRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	return err
}

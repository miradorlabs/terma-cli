package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/sqliteread"
)

const (
	historyDBName      = backfillmeta.DBFile
	storeSchemaVersion = "1"
	storeWritePragmas  = "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=fullfsync(1)&_pragma=temp_store(MEMORY)&_pragma=wal_autocheckpoint(1000)&_pragma=foreign_keys(ON)&_txlock=immediate"
	storeBuildPragmas  = "_pragma=busy_timeout(5000)&_pragma=journal_mode(DELETE)&_pragma=synchronous(FULL)&_pragma=fullfsync(1)&_pragma=temp_store(MEMORY)&_pragma=foreign_keys(ON)&_txlock=immediate"
)

const storeDDL = `
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
  enrollment            TEXT NOT NULL,
  session_key           TEXT NOT NULL,
  project_id            TEXT NOT NULL,
  source_system         TEXT NOT NULL,
  session_id            TEXT NOT NULL,
  state                 TEXT NOT NULL CHECK (state IN ('in_progress', 'done', 'failed')),
  updated_at_ns         INTEGER NOT NULL,
  source_mod_time_ns    INTEGER NOT NULL DEFAULT 0,
  records               INTEGER NOT NULL DEFAULT 0,
  bytes                 INTEGER NOT NULL DEFAULT 0,
  stream_offsets_json   TEXT NOT NULL DEFAULT '',
  attempts              INTEGER NOT NULL DEFAULT 0,
  last_strike_at_ns     INTEGER NOT NULL DEFAULT 0,
  failed_reason         TEXT NOT NULL DEFAULT '',
  rejected_records      INTEGER NOT NULL DEFAULT 0,
  acked_chunks          INTEGER NOT NULL DEFAULT 0,
  acked_chain_hash      TEXT NOT NULL DEFAULT '',
  chunk_target_bytes    INTEGER NOT NULL DEFAULT 0,
  stamp_version         TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (enrollment, session_key)
);
CREATE INDEX IF NOT EXISTS idx_sessions_state ON sessions (enrollment, state);
CREATE TABLE IF NOT EXISTS scan_cache (
  source_system     TEXT NOT NULL,
  session_id        TEXT NOT NULL,
  file_path         TEXT NOT NULL,
  mod_time_ns       INTEGER NOT NULL,
  size_bytes        INTEGER NOT NULL,
  file_count        INTEGER NOT NULL,
  extra_digest      TEXT NOT NULL,
  token_hash        TEXT NOT NULL DEFAULT '',
  parser_version    INTEGER NOT NULL,
  segments_json     TEXT NOT NULL,
  seen_at_ns        INTEGER NOT NULL,
  PRIMARY KEY (source_system, session_id)
);
CREATE INDEX IF NOT EXISTS idx_scan_cache_seen ON scan_cache (seen_at_ns);
CREATE TABLE IF NOT EXISTS backfill_status (
  id                 INTEGER PRIMARY KEY CHECK (id = 1),
  generation         INTEGER NOT NULL DEFAULT 0,
  state              TEXT NOT NULL DEFAULT 'idle',
  started_at_ns      INTEGER NOT NULL DEFAULT 0,
  updated_at_ns      INTEGER NOT NULL DEFAULT 0,
  sessions_done      INTEGER NOT NULL DEFAULT 0,
  sessions_remaining INTEGER NOT NULL DEFAULT 0,
  sessions_failed    INTEGER NOT NULL DEFAULT 0,
  bytes_sent         INTEGER NOT NULL DEFAULT 0,
  wire_bytes_sent    INTEGER NOT NULL DEFAULT 0,
  current_rate_bps     INTEGER NOT NULL DEFAULT 0,
  last_error           TEXT NOT NULL DEFAULT '',
  worker_pid           INTEGER NOT NULL DEFAULT 0,
  deferred_fingerprint TEXT NOT NULL DEFAULT '',
  deferred_passes      INTEGER NOT NULL DEFAULT 0
);
`

type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type Store struct {
	db      *sql.DB
	path    string
	account string
	profile string
	opMu    sync.RWMutex
	writeMu sync.Mutex
	fenced  atomic.Bool
	closed  bool
}

func DBPath(stateDir, account, profile string) (string, error) {
	root, err := backfillmeta.ProfileDir(stateDir, account, profile, "history state")
	if err != nil {
		return "", err
	}
	return filepath.Join(root, historyDBName), nil
}

func storeDSN(path, pragmas string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p, RawQuery: pragmas}).String()
}

func dbExists(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.Mode().IsRegular()
}

func OpenStoreForUpload(stateDir, account, profile string) (*Store, error) {
	return openUploadStore(stateDir, account, profile, nil)
}

func openUploadStore(stateDir, account, profile string, blocked map[string]error) (*Store, error) {
	path, err := DBPath(stateDir, account, profile)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	legacy, err := legacyStateFiles(filepath.Dir(path), account, profile, blocked)
	if err != nil {
		return nil, err
	}
	if !dbExists(path) {
		if err := ensureMigratedDB(path, account, profile, legacy); err != nil {
			return nil, err
		}
		legacy = nil
	}
	s, err := openSoundStore(path, account, profile, legacy)
	if err != nil {
		return nil, err
	}
	if err := s.importStrayJSON(legacy); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func openStore(path, account, profile string) (*Store, error) {
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("history ledger %s is not a regular file", path)
	}
	db, err := sql.Open("sqlite", storeDSN(path, storeWritePragmas))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	s := &Store{db: db, path: path, account: account, profile: profile}
	if err := checkMeta(context.Background(), db, account, profile); err != nil {
		_ = db.Close()
		return nil, err
	}
	if _, err := db.ExecContext(context.Background(), storeDDL); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return s, nil
}

func initSchema(ctx context.Context, q queryer, account, profile string) error {
	if _, err := q.ExecContext(ctx, storeDDL); err != nil {
		return fmt.Errorf("create history ledger: %w", err)
	}
	for k, v := range map[string]string{"schema_version": storeSchemaVersion, "account": account, "profile": profile} {
		if _, err := q.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES (?, ?)`, k, v); err != nil {
			return err
		}
	}
	return checkMeta(ctx, q, account, profile)
}

func checkMeta(ctx context.Context, q queryer, account, profile string) error {
	rows, err := q.QueryContext(ctx, `SELECT key, value FROM meta WHERE key IN ('schema_version', 'account', 'profile')`)
	if err != nil {
		return err
	}
	got := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			_ = rows.Close()
			return err
		}
		got[k] = v
	}
	if err := closeRows(rows); err != nil {
		return err
	}
	if got["account"] != account || got["profile"] != profile {
		return errors.New("history ledger identity mismatch")
	}
	if got["schema_version"] != storeSchemaVersion {
		return fmt.Errorf("history ledger schema %q is not supported", got["schema_version"])
	}
	return nil
}

func closeRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	return err
}

func (s *Store) Path() string { return s.path }

func (s *Store) write(durable bool, fn func(ctx context.Context, tx *sql.Tx) error) error {
	if s == nil {
		return errors.New("history ledger is not open")
	}
	if s.fenced.Load() {
		return ErrYielded
	}
	s.opMu.RLock()
	defer s.opMu.RUnlock()
	if s.fenced.Load() {
		return ErrYielded
	}
	if s.closed {
		return errors.New("history ledger is closed")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ctx := context.Background()
	if durable {
		if _, err := s.db.ExecContext(ctx, `PRAGMA synchronous=FULL`); err != nil {
			return err
		}
		defer func() { _, _ = s.db.ExecContext(ctx, `PRAGMA synchronous=NORMAL`) }()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(ctx, tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) read(fn func(ctx context.Context, q queryer) error) error {
	if s == nil {
		return errors.New("history ledger is not open")
	}
	if s.fenced.Load() {
		return ErrYielded
	}
	s.opMu.RLock()
	defer s.opMu.RUnlock()
	if s.closed {
		return errors.New("history ledger is closed")
	}
	return fn(context.Background(), s.db)
}

func (s *Store) FenceAndClose() {
	if s == nil {
		return
	}
	s.fenced.Store(true)
	_ = s.Close()
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.db.Close()
}

func readLedger(ctx context.Context, path string, fn func(*sql.Tx) error) error {
	var err error
	for range 4 {
		err = sqliteread.Read(ctx, path, fn)
		if !errors.Is(err, sqliteread.ErrChanged) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return err
}

func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }

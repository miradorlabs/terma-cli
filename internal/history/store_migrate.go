package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

const (
	migratedSuffix    = ".migrated"
	ledgerTempSuffix  = ".tmp"
	legacyStateSuffix = ".json"
)

type legacyState struct {
	path  string
	state RouteState
}

func legacyStateFiles(dir, account, profile string) ([]legacyState, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if isNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []legacyState
	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") || name == backfillmeta.JobFile || !strings.HasSuffix(name, legacyStateSuffix) || !ent.Type().IsRegular() {
			continue
		}
		enrollment := strings.TrimSuffix(name, legacyStateSuffix)
		if !backfillmeta.ValidSegment(enrollment) {
			continue
		}
		path := filepath.Join(dir, name)
		st, err := readLegacyState(path, account, profile, enrollment)
		if err != nil {
			return nil, err
		}
		out = append(out, legacyState{path: path, state: st})
	}
	slices.SortFunc(out, func(a, b legacyState) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

func readLegacyState(path, account, profile, enrollment string) (RouteState, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return RouteState{}, err
	}
	var st RouteState
	if err := json.Unmarshal(b, &st); err != nil {
		return RouteState{}, fmt.Errorf("parse history state %s: %w", path, err)
	}
	if st.Account != account || st.Profile != profile || st.Enrollment != enrollment {
		return RouteState{}, fmt.Errorf("history state %s identity mismatch", path)
	}
	return st, nil
}

func ensureMigratedDB(path, account, profile string) error {
	if dbExists(path) {
		return nil
	}
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("history ledger %s is not a regular file", path)
	}
	dir := filepath.Dir(path)
	legacy, err := legacyStateFiles(dir, account, profile)
	if err != nil {
		return err
	}
	tmp := path + ledgerTempSuffix
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		if err := os.Remove(tmp + suffix); err != nil && !isNotExist(err) {
			return err
		}
	}
	if err := buildLedger(tmp, account, profile, legacy); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := syncFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	return retireLegacy(legacy)
}

func buildLedger(tmp, account, profile string, legacy []legacyState) error {
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", storeDSN(tmp, storeBuildPragmas))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	runErr := func() error {
		if err := initSchema(ctx, db, account, profile); err != nil {
			return err
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, l := range legacy {
			if err := importRouteState(ctx, tx, "INSERT OR IGNORE", l.state); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		return tx.Commit()
	}()
	if cerr := db.Close(); runErr == nil {
		runErr = cerr
	}
	return runErr
}

func retireLegacy(legacy []legacyState) error {
	for _, l := range legacy {
		if err := os.Rename(l.path, l.path+migratedSuffix); err != nil && !isNotExist(err) {
			return err
		}
	}
	if len(legacy) > 0 {
		return syncDir(filepath.Dir(legacy[0].path))
	}
	return nil
}

func (s *Store) importStrayJSON() error {
	legacy, err := legacyStateFiles(filepath.Dir(s.path), s.account, s.profile)
	if err != nil || len(legacy) == 0 {
		return err
	}
	if err := s.write(true, func(ctx context.Context, tx *sql.Tx) error {
		for _, l := range legacy {
			if err := importRouteState(ctx, tx, "INSERT OR IGNORE", l.state); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return retireLegacy(legacy)
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	serr := f.Sync()
	if cerr := f.Close(); serr == nil {
		serr = cerr
	}
	return serr
}

var errDirSyncUnsupported = errors.New("directory sync unsupported")

func syncDir(dir string) error {
	err := syncDirOS(dir)
	if errors.Is(err, errDirSyncUnsupported) {
		return nil
	}
	return err
}

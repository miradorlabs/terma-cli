package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var errLedgerDamaged = errors.New("history ledger is damaged")

func openSoundStore(path, account, profile string, legacy []legacyState) (*Store, error) {
	s, err := openStore(path, account, profile)
	if err == nil {
		if err = quickCheck(s.db); err == nil {
			return s, nil
		}
		_ = s.Close()
	}
	if !ledgerDamaged(err) {
		return nil, err
	}
	if err := setLedgerAside(path, time.Now()); err != nil {
		return nil, err
	}
	if err := ensureMigratedDB(path, account, profile, legacy); err != nil {
		return nil, err
	}
	return openStore(path, account, profile)
}

func ledgerDamaged(err error) bool {
	if errors.Is(err, errLedgerDamaged) || strings.Contains(err.Error(), "no such table: meta") {
		return true
	}
	e, ok := errors.AsType[*sqlite.Error](err)
	return ok && (e.Code()&0xff == sqlite3.SQLITE_CORRUPT || e.Code()&0xff == sqlite3.SQLITE_NOTADB)
}

func quickCheck(db *sql.DB) error {
	var answer string
	if err := db.QueryRowContext(context.Background(), `PRAGMA quick_check(1)`).Scan(&answer); err != nil {
		return err
	}
	if answer != "ok" {
		return fmt.Errorf("%w: %s", errLedgerDamaged, answer)
	}
	return nil
}

func setLedgerAside(path string, now time.Time) error {
	aside := path + ".damaged-" + now.UTC().Format("20060102T150405.000000000")
	for _, suffix := range []string{"-wal", "-shm", "-journal", ""} {
		if err := os.Rename(path+suffix, aside+suffix); err != nil && !isNotExist(err) {
			return fmt.Errorf("set the damaged history ledger aside: %w", err)
		}
	}
	return nil
}

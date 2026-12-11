package codex

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/sqliteread"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	codexSessionIndex  = "session_index.jsonl"
	codexStateDBRetry  = 2
	codexStateDBWait   = 20 * time.Millisecond
	codexStateMaxChars = 1024
)

type threadTitle struct {
	Name      string
	Source    string
	UpdatedAt time.Time
}

type codexTitleReaders struct {
	readIndex   func(ctx context.Context, home, threadID string) (threadTitle, bool, error)
	readStateDB func(ctx context.Context, dbPath, threadID string) (named, fallback threadTitle, rowFound bool, err error)
	readT3      func(ctx context.Context, dbPath, nativeID string) (t3state.Title, bool, error)
}

func readThreadTitle(ctx context.Context, threadID string) (threadTitle, bool, error) {
	return readThreadTitleWith(ctx, threadID, codexTitleReaders{
		readIndex:   readSessionIndexTitle,
		readStateDB: readSingleStateDBTitle,
		readT3:      t3state.ReadTitle,
	})
}

func readThreadTitleWith(ctx context.Context, threadID string, r codexTitleReaders) (title threadTitle, found bool, err error) {
	if strings.TrimSpace(threadID) == "" {
		return threadTitle{}, false, nil
	}
	if err := ctx.Err(); err != nil {
		return threadTitle{}, false, err
	}
	home, err := codexHome()
	if err != nil {
		return threadTitle{}, false, err
	}
	idxTitle, idxFound, idxErr := r.readIndex(ctx, home, threadID)
	if idxFound {
		return idxTitle, true, nil
	}
	named, fallback, dbErr := readStateDBTitleWith(ctx, home, threadID, r.readStateDB)
	if named.Name != "" {
		return named, true, nil
	}
	t3Title, t3Found, t3Err := r.readT3(ctx, t3state.DefaultDBPath(), threadID)
	if t3Err == nil && t3Found {
		return threadTitle{Name: t3Title.Text, Source: t3state.EvidenceSource, UpdatedAt: t3Title.UpdatedAt}, true, nil
	}
	if fallback.Name != "" {
		return fallback, true, nil
	}
	if err := ctx.Err(); err != nil {
		return threadTitle{}, false, err
	}
	if idxErr != nil {
		return threadTitle{}, false, idxErr
	}
	if dbErr != nil {
		return threadTitle{}, false, dbErr
	}
	if t3Err != nil {
		return threadTitle{}, false, t3Err
	}
	return threadTitle{}, false, nil
}

func openRegularEvidenceFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, sqliteread.ErrNotRegular
	}
	return f, nil
}

func readSessionIndexTitle(ctx context.Context, home, threadID string) (title threadTitle, found bool, err error) {
	f, err := openRegularEvidenceFile(filepath.Join(home, codexSessionIndex))
	if errors.Is(err, os.ErrNotExist) {
		return threadTitle{}, false, nil
	}
	if err != nil {
		return threadTitle{}, false, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if ctx.Err() != nil {
			return threadTitle{}, false, ctx.Err()
		}
		line := sc.Bytes()
		if !strings.Contains(string(line), threadID) {
			continue
		}
		var rec struct {
			ID         string    `json:"id"`
			ThreadName string    `json:"thread_name"`
			UpdatedAt  time.Time `json:"updated_at"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.ID != threadID {
			continue
		}
		name := strings.TrimSpace(rec.ThreadName)
		if name == "" || (found && rec.UpdatedAt.Before(title.UpdatedAt)) {
			continue
		}
		title, found = threadTitle{Name: name, Source: sourceCodexSessionIndex, UpdatedAt: rec.UpdatedAt}, true
	}
	return title, found, sc.Err()
}

type codexStateDBFile struct {
	version int
	path    string
}

func codexStateDBPaths(home string) []string {
	entries, err := os.ReadDir(home)
	if err != nil {
		return nil
	}
	var files []codexStateDBFile
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if !strings.HasPrefix(n, "state_") || !strings.HasSuffix(n, ".sqlite") {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(n, "state_"), ".sqlite")
		ver, err := strconv.Atoi(mid)
		if err != nil || ver < 0 {
			continue
		}
		files = append(files, codexStateDBFile{version: ver, path: filepath.Join(home, n)})
	}
	slices.SortFunc(files, func(a, b codexStateDBFile) int {
		return cmp.Compare(b.version, a.version)
	})
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.path
	}
	return paths
}

func readStateDBTitleWith(ctx context.Context, home, threadID string, readDB func(ctx context.Context, dbPath, threadID string) (named, fallback threadTitle, rowFound bool, err error)) (named, fallback threadTitle, err error) {
	paths := codexStateDBPaths(home)
	if len(paths) == 0 {
		return threadTitle{}, threadTitle{}, nil
	}
	var firstErr error
	for _, dbPath := range paths {
		curNamed, curFallback, rowFound, readErr := readDB(ctx, dbPath, threadID)
		if readErr != nil {
			if ctx.Err() != nil {
				return threadTitle{}, threadTitle{}, ctx.Err()
			}
			if !errors.Is(readErr, fs.ErrNotExist) && firstErr == nil {
				firstErr = readErr
			}
			continue
		}
		if curNamed.Name != "" {
			return curNamed, curFallback, nil
		}
		if rowFound {
			return threadTitle{}, curFallback, nil
		}
	}
	return threadTitle{}, threadTitle{}, firstErr
}

func readSingleStateDBTitle(ctx context.Context, dbPath, threadID string) (named, fallback threadTitle, rowFound bool, err error) {
	err = sqliteread.ReadRetry(ctx, dbPath, codexStateDBRetry, codexStateDBWait, func(tx *sql.Tx) error {
		var qerr error
		named, fallback, rowFound, qerr = queryCodexStateDBTitle(ctx, tx, threadID)
		return qerr
	})
	if err != nil {
		return threadTitle{}, threadTitle{}, false, err
	}
	return named, fallback, rowFound, nil
}

func codexThreadsColumns(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info('threads')`)
	if err != nil {
		return nil, err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var col string
		if err := rows.Scan(&col); err != nil {
			_ = rows.Close()
			return nil, err
		}
		cols[col] = true
	}
	if err := sqliteread.CloseRows(rows); err != nil {
		return nil, err
	}
	return cols, nil
}

func codexThreadsSelectExprs(cols map[string]bool) (nameExpr, titleExpr, updatedSExpr, updatedMSExpr string) {
	selText := func(col string) string {
		if !cols[col] {
			return "NULL"
		}
		return fmt.Sprintf("substr(CAST(%s AS TEXT), 1, %d)", col, codexStateMaxChars)
	}
	selInt := func(col string) string {
		if !cols[col] {
			return "NULL"
		}
		return fmt.Sprintf("CASE WHEN typeof(%[1]s) = 'integer' THEN %[1]s END", col)
	}
	return selText("name"), selText("title"), selInt("updated_at"), selInt("updated_at_ms")
}

func codexThreadsOrderBy(cols map[string]bool) string {
	switch {
	case cols["updated_at_ms"] && cols["updated_at"]:
		return " ORDER BY COALESCE(CASE WHEN typeof(updated_at_ms) = 'integer' THEN updated_at_ms END, CASE WHEN typeof(updated_at) = 'integer' THEN updated_at * 1000 END, 0) DESC"
	case cols["updated_at_ms"]:
		return " ORDER BY COALESCE(CASE WHEN typeof(updated_at_ms) = 'integer' THEN updated_at_ms END, 0) DESC"
	case cols["updated_at"]:
		return " ORDER BY COALESCE(CASE WHEN typeof(updated_at) = 'integer' THEN updated_at END, 0) DESC"
	default:
		return ""
	}
}

func buildCodexStateDBTitles(rawName, rawTitle sql.NullString, updatedS, updatedMS sql.NullInt64) (named, fallback threadTitle) {
	var at time.Time
	switch {
	case updatedMS.Valid && updatedMS.Int64 > 0:
		at = time.UnixMilli(updatedMS.Int64).UTC()
	case updatedS.Valid && updatedS.Int64 > 0:
		at = time.Unix(updatedS.Int64, 0).UTC()
	}
	if n := strings.TrimSpace(rawName.String); n != "" {
		named = threadTitle{Name: n, Source: sourceCodexStateDB, UpdatedAt: at}
	}
	if t := normalizeCodexTitle(rawTitle.String); t != "" {
		fallback = threadTitle{Name: t, Source: sourceCodexStateDB, UpdatedAt: at}
	}
	return named, fallback
}

func queryCodexStateDBTitle(ctx context.Context, tx *sql.Tx, threadID string) (named, fallback threadTitle, rowFound bool, err error) {
	cols, err := codexThreadsColumns(ctx, tx)
	if err != nil {
		return threadTitle{}, threadTitle{}, false, err
	}
	if !cols["id"] || (!cols["name"] && !cols["title"]) {
		return threadTitle{}, threadTitle{}, false, nil
	}
	nameExpr, titleExpr, updatedSExpr, updatedMSExpr := codexThreadsSelectExprs(cols)
	query := fmt.Sprintf("SELECT %s, %s, %s, %s FROM threads WHERE id = ? LIMIT 1",
		nameExpr, titleExpr, updatedSExpr, updatedMSExpr)
	var (
		rawName, rawTitle   sql.NullString
		updatedS, updatedMS sql.NullInt64
	)
	err = tx.QueryRowContext(ctx, query, threadID).Scan(&rawName, &rawTitle, &updatedS, &updatedMS)
	if errors.Is(err, sql.ErrNoRows) {
		return threadTitle{}, threadTitle{}, false, nil
	}
	if err != nil {
		return threadTitle{}, threadTitle{}, false, err
	}
	named, fallback = buildCodexStateDBTitles(rawName, rawTitle, updatedS, updatedMS)
	return named, fallback, true, nil
}

func normalizeCodexTitle(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

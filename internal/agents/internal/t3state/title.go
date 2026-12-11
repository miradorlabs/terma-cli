package t3state

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/sqliteread"
)

const (
	EvidenceSource     = "t3_state"
	stateDBName        = "statev2.sqlite"
	t3HomeEnv          = "T3CODE_HOME"
	readRetries        = 2
	readRetryBackoff   = 20 * time.Millisecond
	t3TitleMaxChars    = 1024
	t3PayloadMaxBytes  = 64 << 10
	t3MaxCachedDBPaths = 8
)

var t3SnapshotMaxRows = 16384

type Title struct {
	Text      string
	UpdatedAt time.Time
}

var titleCache = sqliteread.NewSnapshotCache[map[string]Title](t3MaxCachedDBPaths)

func DefaultDBPath() string {
	root := os.Getenv(t3HomeEnv)
	if !filepath.IsAbs(root) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		root = filepath.Join(home, ".t3")
	}
	return filepath.Join(root, "userdata", stateDBName)
}

func DBPathFromProviderPath(path string) string {
	if path == "" || !filepath.IsAbs(path) {
		return ""
	}
	cur := filepath.Clean(path)
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		if filepath.Base(cur) == "providers" && filepath.Base(parent) == "userdata" {
			return filepath.Join(parent, stateDBName)
		}
		cur = parent
	}
}

func ReadTitle(ctx context.Context, dbPath, nativeID string) (Title, bool, error) {
	if dbPath == "" || nativeID == "" {
		return Title{}, false, nil
	}
	var (
		title Title
		found bool
	)
	err := sqliteread.ReadRetry(ctx, dbPath, readRetries, readRetryBackoff, func(tx *sql.Tx) error {
		var qerr error
		title, found, qerr = queryTitle(ctx, tx, nativeID)
		return qerr
	})
	if errors.Is(err, fs.ErrNotExist) {
		return Title{}, false, nil
	}
	if err != nil {
		return Title{}, false, err
	}
	return title, found, nil
}

func ReadTitleCached(ctx context.Context, dbPath, nativeID string) (Title, bool, error) {
	if dbPath == "" || nativeID == "" {
		return Title{}, false, nil
	}
	titles, exists, err := titleCache.GetOrLoad(ctx, dbPath, true, func(loadCtx context.Context) (map[string]Title, error) {
		var out map[string]Title
		err := sqliteread.ReadRetry(loadCtx, dbPath, readRetries, readRetryBackoff, func(tx *sql.Tx) error {
			var qerr error
			out, qerr = queryAllTitles(loadCtx, tx)
			return qerr
		})
		return out, err
	})
	if err != nil || !exists {
		return Title{}, false, err
	}
	title, found := titles[nativeID]
	return title, found, nil
}

func hasProjectionColumns(ctx context.Context, tx *sql.Tx) (bool, error) {
	okProvider, err := hasTableColumns(ctx, tx, "orchestration_v2_projection_provider_threads", "thread_id", "payload_json", "updated_at")
	if err != nil || !okProvider {
		return false, err
	}
	return hasTableColumns(ctx, tx, "orchestration_v2_projection_threads", "thread_id", "title", "updated_at", "deleted_at")
}

func hasTableColumns(ctx context.Context, tx *sql.Tx, table string, required ...string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return false, err
		}
		cols[name] = true
	}
	if err := sqliteread.CloseRows(rows); err != nil {
		return false, err
	}
	for _, req := range required {
		if !cols[req] {
			return false, nil
		}
	}
	return true, nil
}

func isPlainJSONToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func queryTitle(ctx context.Context, tx *sql.Tx, nativeID string) (Title, bool, error) {
	ok, err := hasProjectionColumns(ctx, tx)
	if err != nil || !ok {
		return Title{}, false, err
	}
	var rawTitle, rawUpdated sql.NullString
	if isPlainJSONToken(nativeID) {
		err = tx.QueryRowContext(ctx, `
			SELECT substr(CAST(t.title AS TEXT), 1, ?), t.updated_at
			FROM orchestration_v2_projection_provider_threads pt
			JOIN orchestration_v2_projection_threads t ON t.thread_id = pt.thread_id
			WHERE length(CAST(pt.payload_json AS BLOB)) <= ?
			  AND instr(pt.payload_json, ?) > 0
			  AND json_valid(pt.payload_json)
			  AND json_extract(pt.payload_json, '$.nativeThreadRef.nativeId') = ?
			  AND t.deleted_at IS NULL
			ORDER BY pt.updated_at DESC
			LIMIT 1
		`, t3TitleMaxChars, t3PayloadMaxBytes, nativeID, nativeID).Scan(&rawTitle, &rawUpdated)
	} else {
		err = tx.QueryRowContext(ctx, `
			SELECT substr(CAST(t.title AS TEXT), 1, ?), t.updated_at
			FROM orchestration_v2_projection_provider_threads pt
			JOIN orchestration_v2_projection_threads t ON t.thread_id = pt.thread_id
			WHERE length(CAST(pt.payload_json AS BLOB)) <= ?
			  AND json_valid(pt.payload_json)
			  AND json_extract(pt.payload_json, '$.nativeThreadRef.nativeId') = ?
			  AND t.deleted_at IS NULL
			ORDER BY pt.updated_at DESC
			LIMIT 1
		`, t3TitleMaxChars, t3PayloadMaxBytes, nativeID).Scan(&rawTitle, &rawUpdated)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Title{}, false, nil
	}
	if err != nil {
		return Title{}, false, err
	}
	title, valid := buildTitle(rawTitle.String, rawUpdated)
	return title, valid, nil
}

func queryAllTitles(ctx context.Context, tx *sql.Tx) (map[string]Title, error) {
	ok, err := hasProjectionColumns(ctx, tx)
	if err != nil || !ok {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT json_extract(pt.payload_json, '$.nativeThreadRef.nativeId'), substr(CAST(t.title AS TEXT), 1, ?), t.updated_at
		FROM orchestration_v2_projection_provider_threads pt
		JOIN orchestration_v2_projection_threads t ON t.thread_id = pt.thread_id
		WHERE length(CAST(pt.payload_json AS BLOB)) <= ?
		  AND json_valid(pt.payload_json)
		  AND t.deleted_at IS NULL
		ORDER BY pt.updated_at DESC
		LIMIT ?
	`, t3TitleMaxChars, t3PayloadMaxBytes, t3SnapshotMaxRows)
	if err != nil {
		return nil, err
	}
	out := map[string]Title{}
	seen := map[string]bool{}
	for rows.Next() {
		var nativeID, rawTitle, rawUpdated sql.NullString
		if err := rows.Scan(&nativeID, &rawTitle, &rawUpdated); err != nil {
			_ = rows.Close()
			return nil, err
		}
		id := strings.TrimSpace(nativeID.String)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if title, valid := buildTitle(rawTitle.String, rawUpdated); valid {
			out[id] = title
		}
	}
	return out, sqliteread.CloseRows(rows)
}

func buildTitle(raw string, rawUpdated sql.NullString) (Title, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return Title{}, false
	}
	var at time.Time
	if rawUpdated.Valid {
		if parsed, err := time.Parse(time.RFC3339Nano, rawUpdated.String); err == nil {
			at = parsed.UTC()
		}
	}
	return Title{Text: text, UpdatedAt: at}, true
}

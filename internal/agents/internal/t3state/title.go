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
	EvidenceSource   = "t3_state"
	stateDBName      = "statev2.sqlite"
	t3HomeEnv        = "T3CODE_HOME"
	readRetries      = 2
	readRetryBackoff = 20 * time.Millisecond
)

type Title struct {
	Text      string
	UpdatedAt time.Time
}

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

func queryTitle(ctx context.Context, tx *sql.Tx, nativeID string) (Title, bool, error) {
	var tables int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name IN ('orchestration_v2_projection_provider_threads', 'orchestration_v2_projection_threads')`,
	).Scan(&tables); err != nil {
		return Title{}, false, err
	}
	if tables != 2 {
		return Title{}, false, nil
	}
	var rawTitle, rawUpdated sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT t.title, t.updated_at
		FROM orchestration_v2_projection_provider_threads pt
		JOIN orchestration_v2_projection_threads t ON t.thread_id = pt.thread_id
		WHERE json_valid(pt.payload_json)
		  AND json_extract(pt.payload_json, '$.nativeThreadRef.nativeId') = ?
		  AND t.deleted_at IS NULL
		ORDER BY pt.updated_at DESC
		LIMIT 1
	`, nativeID).Scan(&rawTitle, &rawUpdated)
	if errors.Is(err, sql.ErrNoRows) {
		return Title{}, false, nil
	}
	if err != nil {
		return Title{}, false, err
	}
	text := strings.TrimSpace(rawTitle.String)
	if text == "" {
		return Title{}, false, nil
	}
	var at time.Time
	if rawUpdated.Valid {
		if parsed, err := time.Parse(time.RFC3339Nano, rawUpdated.String); err == nil {
			at = parsed.UTC()
		}
	}
	return Title{Text: text, UpdatedAt: at}, true, nil
}

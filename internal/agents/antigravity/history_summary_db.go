package antigravity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/sqliteread"
)

const (
	antigravitySummariesDBName       = "conversation_summaries.db"
	antigravitySummariesDBTable      = "conversation_summaries"
	antigravitySummaryRawMaxBytes    = 1 << 20
	antigravitySummaryColumnMaxBytes = 64 << 10
)

var antigravitySummaryColumns = []string{"conversation_id", "raw_summary", "workspace_uris", "parent_conversation_id", "agent_name"}

func readAntigravitySummariesDB(ctx context.Context, path string, ids []string) (map[string]antigravitySummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var err error
	for attempt := 0; attempt <= antigravitySummaryRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(antigravitySummaryBackoff):
			}
		}
		var summaries map[string]antigravitySummary
		err = sqliteread.Read(ctx, path, func(tx *sql.Tx) error {
			summaries, err = loadAntigravitySummariesDB(ctx, tx, ids)
			return err
		})
		switch {
		case err == nil:
			return summaries, nil
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case !errors.Is(err, sqliteread.ErrChanged):
			return nil, err
		}
	}
	return nil, err
}

func loadAntigravitySummariesDB(ctx context.Context, tx *sql.Tx, ids []string) (map[string]antigravitySummary, error) {
	cols, err := antigravitySummaryDBColumns(ctx, tx)
	if err != nil || !cols["conversation_id"] {
		return nil, err
	}
	column := func(name string, limit int) string {
		if !cols[name] {
			return "NULL"
		}
		return fmt.Sprintf("CASE WHEN length(CAST(%[1]s AS BLOB)) <= %[2]d THEN %[1]s END", name, limit)
	}
	stmt, err := tx.PrepareContext(ctx, fmt.Sprintf("SELECT %s, %s, %s, %s FROM %s WHERE conversation_id = ?",
		column("raw_summary", antigravitySummaryRawMaxBytes),
		column("workspace_uris", antigravitySummaryColumnMaxBytes),
		column("parent_conversation_id", antigravitySummaryColumnMaxBytes),
		column("agent_name", antigravitySummaryColumnMaxBytes),
		antigravitySummariesDBTable))
	if err != nil {
		return nil, err
	}
	defer func() { _ = stmt.Close() }()
	out := map[string]antigravitySummary{}
	for _, id := range ids {
		var (
			raw                 []byte
			uris, parent, agent sql.NullString
		)
		switch err := stmt.QueryRowContext(ctx, id).Scan(&raw, &uris, &parent, &agent); {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			return nil, err
		}
		out[id] = antigravityDBSummary(raw, uris.String, parent.String, agent.String)
	}
	return out, nil
}

func antigravitySummaryDBColumns(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", antigravitySummariesDBTable)
	if err != nil {
		return nil, err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if slices.Contains(antigravitySummaryColumns, name) {
			cols[name] = true
		}
	}
	return cols, sqliteread.CloseRows(rows)
}

func antigravityDBSummary(raw []byte, uris, parent, agent string) antigravitySummary {
	var s antigravitySummary
	if len(raw) > 0 {
		if parsed, err := parseAntigravitySummary(raw); err == nil {
			s = parsed
		}
	}
	if len(s.workspaces) == 0 && uris != "" {
		var list []string
		if json.Unmarshal([]byte(uris), &list) == nil {
			for _, uri := range list {
				if uri == "" {
					continue
				}
				s.workspaces = append(s.workspaces, antigravityWorkspace{folder: parseFileURI(uri)})
			}
		}
	}
	if s.parentID == "" {
		s.parentID = parent
	}
	if s.agentName == "" {
		s.agentName = agent
	}
	return s
}

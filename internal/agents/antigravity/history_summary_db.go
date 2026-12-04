package antigravity

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/sqliteread"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	antigravitySummariesDBName       = "conversation_summaries.db"
	antigravitySummariesDBTable      = "conversation_summaries"
	antigravitySummariesDBMaxRows    = 1 << 20
	antigravitySummaryRawMaxBytes    = 1 << 20
	antigravitySummaryColumnMaxBytes = 64 << 10
)

var antigravitySummaryColumns = []string{"conversation_id", "raw_summary", "workspace_uris", "parent_conversation_id", "agent_name"}

type summariesStamp [3]os.FileInfo

func stampSummariesDB(path string) (summariesStamp, error) {
	var st summariesStamp
	for i, suffix := range []string{"", "-wal", "-journal"} {
		info, err := os.Lstat(path + suffix)
		switch {
		case errors.Is(err, fs.ErrNotExist) && suffix != "":
			continue
		case err != nil:
			return st, err
		case !info.Mode().IsRegular():
			return st, sqliteread.ErrNotRegular
		}
		st[i] = info
	}
	return st, nil
}

func (a summariesStamp) same(b summariesStamp) bool {
	for i := range a {
		switch {
		case a[i] == nil || b[i] == nil:
			if a[i] != b[i] {
				return false
			}
		case !os.SameFile(a[i], b[i]) || a[i].Size() != b[i].Size() || !a[i].ModTime().Equal(b[i].ModTime()):
			return false
		}
	}
	return true
}

type cachedSummariesDB struct {
	stamp     summariesStamp
	summaries map[string]antigravitySummary
}

var antigravitySummaryDBCache = struct {
	sync.Mutex
	byPath map[string]cachedSummariesDB
}{byPath: map[string]cachedSummariesDB{}}

func readAntigravitySummariesDB(ctx context.Context, path string) (map[string]antigravitySummary, error) {
	var lastErr error
	for attempt := 0; attempt <= antigravitySummaryRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(antigravitySummaryBackoff)
		}
		stamp, err := stampSummariesDB(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		antigravitySummaryDBCache.Lock()
		hit, ok := antigravitySummaryDBCache.byPath[path]
		antigravitySummaryDBCache.Unlock()
		if ok && hit.stamp.same(stamp) {
			return hit.summaries, nil
		}
		var summaries map[string]antigravitySummary
		err = sqliteread.Read(ctx, path, func(tx *sql.Tx) error {
			summaries, err = loadAntigravitySummariesDB(ctx, tx)
			return err
		})
		switch {
		case err == nil:
			antigravitySummaryDBCache.Lock()
			antigravitySummaryDBCache.byPath[path] = cachedSummariesDB{stamp: stamp, summaries: summaries}
			antigravitySummaryDBCache.Unlock()
			return summaries, nil
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case !errors.Is(err, sqliteread.ErrChanged):
			return nil, err
		}
		lastErr = err
	}
	return nil, lastErr
}

func loadAntigravitySummariesDB(ctx context.Context, tx *sql.Tx) (map[string]antigravitySummary, error) {
	cols, err := antigravitySummaryDBColumns(ctx, tx)
	if err != nil || !cols["conversation_id"] {
		return nil, err
	}
	column := func(name string, limit int) string {
		if !cols[name] {
			return "NULL"
		}
		return fmt.Sprintf("CASE WHEN length(%[1]s) <= %[2]d THEN %[1]s END", name, limit)
	}
	query := fmt.Sprintf("SELECT %s, %s, %s, %s, %s FROM %s LIMIT %d",
		column("conversation_id", antigravitySummaryColumnMaxBytes),
		column("raw_summary", antigravitySummaryRawMaxBytes),
		column("workspace_uris", antigravitySummaryColumnMaxBytes),
		column("parent_conversation_id", antigravitySummaryColumnMaxBytes),
		column("agent_name", antigravitySummaryColumnMaxBytes),
		antigravitySummariesDBTable, antigravitySummariesDBMaxRows+1)
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	out := map[string]antigravitySummary{}
	n, total := 0, 0
	for rows.Next() {
		var (
			id, uris, parent, agent sql.NullString
			raw                     []byte
		)
		if err := rows.Scan(&id, &raw, &uris, &parent, &agent); err != nil {
			_ = rows.Close()
			return nil, err
		}
		n++
		total += len(raw) + len(uris.String)
		if n > antigravitySummariesDBMaxRows || total > antigravitySummariesMaxBytes {
			_ = rows.Close()
			return nil, errors.New("summaries are too long")
		}
		if !session.ValidID(id.String) {
			continue
		}
		out[id.String] = antigravityDBSummary(raw, uris.String, parent.String, agent.String)
	}
	if err := sqliteread.CloseRows(rows); err != nil {
		return nil, err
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

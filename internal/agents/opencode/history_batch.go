//go:build historyupload_qa && !windows

package opencode

import (
	"context"
	"database/sql"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (Agent) StatHistoryBatch(ctx context.Context, path string, ids []string) (map[string]agents.HistorySessionSnapshot, error) {
	snapshots := make(map[string]agents.HistorySessionSnapshot, len(ids))
	err := withOpenCodeDB(ctx, path, func(tx *sql.Tx) error {
		schema, err := detectSchema(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now()
		for _, id := range ids {
			st, err := statSessionTx(ctx, tx, schema, id, now)
			if err != nil {
				return err
			}
			snapshots[id] = agents.HistorySessionSnapshot{ModTime: time.UnixMilli(st.modTime), Busy: st.busy, Token: path + "\x00" + id + "\x00" + st.token}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return snapshots, nil
}

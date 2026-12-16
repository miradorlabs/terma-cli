//go:build historyupload_qa

package history

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const ReviewBuild = true

type batchStatter interface {
	agents.HistorySessionStatter
	StatHistoryBatch(context.Context, string, []string) (map[string]agents.HistorySessionSnapshot, error)
}

func (g *holdingsGuard) guardInputs(ctx context.Context, ids []string) (*inputCheck, error) {
	if !g.opts.ReviewUploads {
		return nil, nil
	}
	if g.opts.ReviewAllowed == nil || !g.opts.ReviewAllowed() {
		return nil, errInventory
	}
	check := &inputCheck{resolver: g.opts.attemptResolver(), digests: map[*routeSessionPlan]string{}}
	type database struct{ source, path string }
	batches := map[database][]*routeSessionPlan{}
	for _, id := range ids {
		for _, sp := range g.byID[id] {
			if _, ok := sp.source.(batchStatter); !ok || sp.review == nil {
				continue
			}
			if _, ok := check.digests[sp]; ok {
				continue
			}
			if sp.file.CompanionReadError != "" {
				return nil, errInventory
			}
			key := database{sp.file.SourceSystem, sp.file.Path}
			batches[key] = append(batches[key], sp)
			check.digests[sp] = ""
		}
	}
	for db, plans := range batches {
		keys := make([]string, len(plans))
		for i, sp := range plans {
			keys[i] = sp.file.SessionID
		}
		snapshots, err := plans[0].source.(batchStatter).StatHistoryBatch(ctx, db.path, keys)
		if err != nil {
			return nil, err
		}
		for _, sp := range plans {
			snap, ok := snapshots[sp.file.SessionID]
			if !ok || snap.Busy {
				return nil, errInventory
			}
			check.digests[sp] = reviewHash(sp.file, snap)
		}
	}
	return check, nil
}

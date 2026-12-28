package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	aiSessionsHoldingsPath  = "/v1/ai/sessions/holdings"
	HoldingsBatchSize       = 2000
	holdingsMaxElementBytes = 256
	holdingsMaxReqBodyBytes = 480 << 10
)

type holdingsBatchRequest struct {
	SessionIDs []string `json:"session_ids"`
}

type holdingsBatchResponse struct {
	Holdings *[]struct {
		SourceSystem string `json:"source_system"`
		SessionID    string `json:"session_id"`
	} `json:"holdings"`
	ProjectID string `json:"project_id"`
}

func normalizeHoldingsIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func splitLongHoldingsIDs(ids []string) (batchable, long []string) {
	for _, id := range ids {
		if len(id) > holdingsMaxElementBytes {
			long = append(long, id)
		} else {
			batchable = append(batchable, id)
		}
	}
	return batchable, long
}

func buildHoldingsBatches(ids []string, maxIDs, maxBody int) [][]string {
	if maxIDs <= 0 {
		maxIDs = HoldingsBatchSize
	}
	if maxBody <= 0 {
		maxBody = holdingsMaxReqBodyBytes
	}
	const envelope = len(`{"session_ids":[]}`)
	var batches [][]string
	var cur []string
	size := envelope
	for _, id := range ids {
		encoded, _ := json.Marshal(id)
		add := len(encoded)
		if len(cur) > 0 && (len(cur) >= maxIDs || size+add+1 > maxBody) {
			batches = append(batches, cur)
			cur, size = nil, envelope
		}
		if len(cur) > 0 {
			add++
		}
		cur = append(cur, id)
		size += add
	}
	if len(cur) > 0 {
		batches = append(batches, cur)
	}
	return batches
}

func isHoldingsBatchUnsupported(err error) bool {
	apiErr, ok := errors.AsType[*api.Error](err)
	return ok && !apiErr.FromAuthHost && !apiErr.WebPage && apiErr.StatusCode == http.StatusNotFound
}

func (c *APIHoldingsChecker) legacyOnly(client *api.Client) bool {
	_, ok := c.fallbackLegacyGET.Load(client.BaseURL())
	return ok
}

type holdingsSlots chan struct{}

func (s holdingsSlots) run(ctx context.Context, fn func() error) error {
	select {
	case s <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s }()
	return fn()
}

func (c *APIHoldingsChecker) checkBatched(ctx context.Context, client *api.Client, project routing.Project, ids []string, gate *pauseGate, add func(sourceSystem, sessionID string)) error {
	slots := make(holdingsSlots, holdingsWorkers)
	legacy := func(ctx context.Context, ids []string) error {
		return c.checkLegacyIDs(ctx, client, project, ids, gate, slots, add)
	}
	batchable, long := splitLongHoldingsIDs(ids)
	batches := buildHoldingsBatches(batchable, c.BatchSize, c.BatchMaxBytes)
	err := forEachJob(ctx, batches, func(ctx context.Context, batch []string) error {
		if c.legacyOnly(client) {
			return legacy(ctx, batch)
		}
		err := slots.run(ctx, func() error { return c.postBatch(ctx, client, project, batch, gate, add) })
		if !isHoldingsBatchUnsupported(err) {
			return err
		}
		c.fallbackLegacyGET.Store(client.BaseURL(), true)
		return legacy(ctx, batch)
	})
	if err != nil || len(long) == 0 {
		return err
	}
	return legacy(ctx, long)
}

func (c *APIHoldingsChecker) postBatch(ctx context.Context, client *api.Client, project routing.Project, batch []string, gate *pauseGate, add func(sourceSystem, sessionID string)) error {
	var resp holdingsBatchResponse
	ctx = guardHoldingsBatch(ctx, batch)
	req := holdingsBatchRequest{SessionIDs: batch}
	if err := c.doHoldingsCall(ctx, client, gate, func(ctx context.Context) error {
		resp = holdingsBatchResponse{}
		return client.Post(ctx, aiSessionsHoldingsPath, req, &resp)
	}); err != nil {
		return err
	}
	if resp.Holdings == nil {
		return fmt.Errorf("unexpected holdings response envelope from %s", aiSessionsHoldingsPath)
	}
	if resp.ProjectID == "" || resp.ProjectID != project.ProjectID {
		return fmt.Errorf("holdings response project_id %q does not match requested project %q", resp.ProjectID, project.ProjectID)
	}
	for _, h := range *resp.Holdings {
		add(h.SourceSystem, h.SessionID)
	}
	return nil
}

func (c *APIHoldingsChecker) checkLegacyIDs(ctx context.Context, client *api.Client, project routing.Project, ids []string, gate *pauseGate, slots holdingsSlots, add func(sourceSystem, sessionID string)) error {
	filters, err := holdingsFilters(ids, c.ChunkSize, c.MaxFilterBytes)
	if err != nil {
		return err
	}
	return forEachJob(ctx, filters, func(ctx context.Context, f holdingsFilter) error {
		ctx = guardHoldingsBatch(ctx, f.ids)
		return slots.run(ctx, func() error { return c.checkFilter(ctx, client, project, f.filter, gate, add) })
	})
}

func forEachJob[T any](ctx context.Context, jobs []T, fn func(context.Context, T) error) error {
	if len(jobs) == 0 {
		return nil
	}
	if len(jobs) == 1 {
		return fn(ctx, jobs[0])
	}
	workCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	queue := make(chan T, len(jobs))
	for _, j := range jobs {
		queue <- j
	}
	close(queue)
	var wg sync.WaitGroup
	for range min(holdingsWorkers, len(jobs)) {
		wg.Go(func() {
			for j := range queue {
				if workCtx.Err() != nil {
					return
				}
				if err := fn(workCtx, j); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	wg.Wait()
	return context.Cause(workCtx)
}

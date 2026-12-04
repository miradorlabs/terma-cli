package history

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	HoldingsChunkSize      = 75
	holdingsWorkers        = 4
	HoldingsMaxFilterBytes = 3800
	holdingsPerPage        = 200
	holdingsMaxPages       = 500
	aiSessionsPath         = "/v1/ai/sessions"
)

type HeldSet struct {
	bySourceID map[string]bool
	byID       map[string]bool
}

func NewHeldSet() HeldSet {
	return HeldSet{
		bySourceID: map[string]bool{},
		byID:       map[string]bool{},
	}
}

func (h *HeldSet) Add(sourceSystem, sessionID string) {
	if sessionID == "" {
		return
	}
	if h.bySourceID == nil {
		h.bySourceID = map[string]bool{}
	}
	if h.byID == nil {
		h.byID = map[string]bool{}
	}
	if sourceSystem != "" {
		h.bySourceID[SessionKey(sourceSystem, sessionID)] = true
	} else {
		h.byID[sessionID] = true
	}
}

func (h HeldSet) Contains(sourceSystem, sessionID string) bool {
	if h.bySourceID[SessionKey(sourceSystem, sessionID)] {
		return true
	}
	return h.byID[sessionID]
}

type HoldingsChecker interface {
	Check(ctx context.Context, project routing.Project, sessionIDs []string) (HeldSet, error)
}

type APIHoldingsChecker struct {
	ClientFor      func(projectID string) (*api.Client, error)
	ChunkSize      int
	MaxFilterBytes int
	Keepalive      *Keepalive
	Sleep          func(context.Context, time.Duration) error
	Rand           func() float64
}

type listSessionsResponse struct {
	Sessions *[]struct {
		SourceSystem string `json:"source_system"`
		SessionID    string `json:"session_id"`
		Historical   bool   `json:"historical"`
	} `json:"sessions"`
	Pagination *struct {
		Page       int `json:"page"`
		PerPage    int `json:"per_page"`
		Total      int `json:"total"`
		TotalPages int `json:"total_pages"`
	} `json:"pagination"`
	ProjectID string `json:"project_id"`
}

func (c *APIHoldingsChecker) Check(ctx context.Context, project routing.Project, sessionIDs []string) (HeldSet, error) {
	held := NewHeldSet()
	if len(sessionIDs) == 0 {
		return held, nil
	}
	if c == nil || c.ClientFor == nil {
		return HeldSet{}, fmt.Errorf("holdings checker is not configured")
	}
	chunkSize := c.ChunkSize
	if chunkSize <= 0 {
		chunkSize = HoldingsChunkSize
	}
	maxBytes := c.MaxFilterBytes
	if maxBytes <= 0 {
		maxBytes = HoldingsMaxFilterBytes
	}
	filters, err := BuildSessionIDFilterChunks(sessionIDs, chunkSize, maxBytes)
	if err != nil {
		return HeldSet{}, err
	}
	client, err := c.ClientFor(project.ProjectID)
	if err != nil {
		return HeldSet{}, err
	}
	var mu sync.Mutex
	gate := &pauseGate{}
	err = forEachFilter(ctx, filters, func(ctx context.Context, filter string) error {
		return c.checkFilter(ctx, client, project, filter, gate, func(sourceSystem, sessionID string) {
			mu.Lock()
			defer mu.Unlock()
			held.Add(sourceSystem, sessionID)
		})
	})
	if err != nil {
		return HeldSet{}, err
	}
	return held, nil
}

func forEachFilter(ctx context.Context, filters []string, fn func(context.Context, string) error) error {
	if len(filters) == 1 {
		return fn(ctx, filters[0])
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan string, len(filters))
	for _, f := range filters {
		jobs <- f
	}
	close(jobs)
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	for range min(holdingsWorkers, len(filters)) {
		wg.Go(func() {
			for f := range jobs {
				if workCtx.Err() != nil {
					return
				}
				if err := fn(workCtx, f); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					mu.Unlock()
					return
				}
			}
		})
	}
	wg.Wait()
	if firstErr == nil {
		firstErr = ctx.Err()
	}
	return firstErr
}

func (c *APIHoldingsChecker) checkFilter(ctx context.Context, client *api.Client, project routing.Project, filter string, gate *pauseGate, add func(sourceSystem, sessionID string)) error {
	for page := 1; page <= holdingsMaxPages; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		q := url.Values{
			"filter":   {filter},
			"per_page": {strconv.Itoa(holdingsPerPage)},
			"page":     {strconv.Itoa(page)},
			"view":     {"basic"},
		}
		var resp listSessionsResponse
		if err := c.getPage(ctx, client, q, &resp, gate); err != nil {
			return err
		}
		if resp.Sessions == nil || resp.Pagination == nil || resp.Pagination.Page < 1 || resp.Pagination.PerPage < 1 {
			return fmt.Errorf("unexpected holdings response envelope from %s", aiSessionsPath)
		}
		if resp.ProjectID == "" || resp.ProjectID != project.ProjectID {
			return fmt.Errorf("holdings response project_id %q does not match requested project %q", resp.ProjectID, project.ProjectID)
		}
		if resp.Pagination.Page != page {
			return fmt.Errorf("holdings response page %d does not match requested page %d", resp.Pagination.Page, page)
		}
		for _, s := range *resp.Sessions {
			add(s.SourceSystem, s.SessionID)
		}
		if resp.Pagination.TotalPages <= page {
			return nil
		}
		if len(*resp.Sessions) == 0 {
			return fmt.Errorf("holdings page %d is empty but total_pages=%d", page, resp.Pagination.TotalPages)
		}
		if page == holdingsMaxPages {
			return fmt.Errorf("holdings pagination exceeded %d pages (total_pages=%d)", holdingsMaxPages, resp.Pagination.TotalPages)
		}
	}
	return nil
}

func (c *APIHoldingsChecker) getPage(ctx context.Context, client *api.Client, q url.Values, out *listSessionsResponse, gate *pauseGate) error {
	throttle := newThrottleTracker(c.Rand)
	sleep := c.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	if err := gate.wait(ctx, sleep); err != nil {
		return err
	}
	for {
		var err error
		c.Keepalive.runInFlight(ctx, RetryPhaseHoldings, func() { err = client.Get(ctx, aiSessionsPath, q, out) })
		apiErr, ok := errors.AsType[*api.Error](err)
		if !ok || (apiErr.StatusCode != http.StatusTooManyRequests && apiErr.StatusCode != http.StatusServiceUnavailable) {
			return err
		}
		wait, fits := throttle.next(apiErr.RetryAfter)
		if !fits {
			return err
		}
		resumeAt := time.Now().Add(wait)
		gate.hold(resumeAt)
		if err := c.Keepalive.sleep(ctx, wait, RetryPhaseHoldings, apiErr.StatusCode, sleep); err != nil {
			return err
		}
		gate.passed(resumeAt)
	}
}

func BuildSessionIDFilterChunks(ids []string, maxIDs, maxBytes int) ([]string, error) {
	if maxIDs <= 0 {
		maxIDs = HoldingsChunkSize
	}
	if maxBytes <= 0 {
		maxBytes = HoldingsMaxFilterBytes
	}
	unique := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	slices.Sort(unique)

	var chunks []string
	var cur strings.Builder
	curCount := 0
	flush := func() {
		if curCount > 0 {
			chunks = append(chunks, cur.String())
			cur.Reset()
			curCount = 0
		}
	}
	for _, id := range unique {
		clause := `session_id="` + escapeFilterString(id) + `"`
		if len(clause) > maxBytes {
			return nil, fmt.Errorf("session_id %q exceeds filter byte limit (%d > %d)", id, len(clause), maxBytes)
		}
		addLen := len(clause)
		if curCount > 0 {
			addLen += len(" OR ")
		}
		if curCount >= maxIDs || (curCount > 0 && cur.Len()+addLen > maxBytes) {
			flush()
		}
		if curCount > 0 {
			cur.WriteString(" OR ")
		}
		cur.WriteString(clause)
		curCount++
	}
	flush()
	return chunks, nil
}

func escapeFilterString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`)
	return r.Replace(s)
}

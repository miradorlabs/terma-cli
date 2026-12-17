package history

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type statusEvent struct {
	Kind    string    `json:"kind"`
	ID      string    `json:"upload_id"`
	Started time.Time `json:"started_at"`
	Sent    int       `json:"sessions_sent"`
	Failed  int       `json:"sessions_failed"`
	Total   *int      `json:"sessions_total,omitempty"`
	Issues  *bool     `json:"with_issues,omitempty"`
}

type uploadStatus struct {
	ID           string
	Started      time.Time
	Finish       *statusEvent `json:",omitempty"`
	Pending      []string     `json:",omitempty"`
	PendingSince time.Time    `json:",omitzero"`
	Sent, Failed int
	Issues       bool
	Closed       bool
	lastProgress time.Time
}

func (s *uploadStatus) save(store *Store) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return store.write(true, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta (key,value) VALUES ('upload_status',?)`, string(data))
		return err
	})
}

func beginUploadStatus(ctx context.Context, opts Options) (*uploadStatus, time.Time) {
	var s uploadStatus
	var data string
	err := opts.store.read(func(ctx context.Context, q queryer) error {
		return q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='upload_status'`).Scan(&data)
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, opts.Now()
	}
	if err == nil {
		if json.Unmarshal([]byte(data), &s) != nil || s.ID == "" || s.Started.IsZero() || s.Closed {
			return nil, time.Time{}
		}
		if s.Finish != nil {
			if s.deliver(ctx, opts) {
				return nil, s.PendingSince
			}
			return nil, time.Time{}
		}
	}
	if opts.StatusOutcome == nil {
		return nil, time.Time{}
	}
	return &s, time.Time{}
}

func (s *uploadStatus) start(ctx context.Context, opts Options) *uploadStatus {
	if s.ID == "" {
		s.ID, s.Started = uuid.NewString(), opts.Now().UTC()
		if s.save(opts.store) != nil {
			return nil
		}
		go sendStatus(ctx, opts, statusEvent{Kind: "started", ID: s.ID, Started: s.Started}, nil)
	}
	return s
}

func (s *uploadStatus) event(kind string, sum *Summary, prev backfillmeta.Status, total *int) statusEvent {
	e := statusEvent{Kind: kind, ID: s.ID, Started: s.Started}
	e.Sent = max(prev.SessionsDone, s.Sent+sum.SentSessions)
	e.Failed = max(prev.SessionsFailed, s.Failed+newFailures(sum))
	if total != nil {
		e.Total = new(*total + s.Sent + s.Failed)
	}
	return e
}

func (s *uploadStatus) progress(ctx context.Context, opts Options, sum *Summary, p *progressWriter, total *int) {
	now := opts.Now()
	if now.Sub(s.lastProgress) < time.Minute {
		return
	}
	s.lastProgress = now
	go sendStatus(ctx, opts, s.event("progress", sum, p.snapshot(), total), nil)
}

func (s *uploadStatus) finish(ctx context.Context, opts Options, sum *Summary, err error, p *progressWriter, total *int) bool {
	prev := p.snapshot()
	done, issues := opts.StatusOutcome(*sum, err, prev)
	e := s.event("finished", sum, prev, total)
	s.Sent, s.Failed = e.Sent, e.Failed
	s.Issues = s.Issues || issues || e.Failed > 0 || sum.SkippedSegments[SkipRecordTooLarge] > 0 || sum.SkippedSessions[SkipRecordTooLarge] > 0
	if !done || ctx.Err() != nil {
		_ = s.save(opts.store)
		return false
	}
	e.Issues = &s.Issues
	s.Finish = &e
	return s.deliver(ctx, opts)
}

func (s *uploadStatus) deliver(ctx context.Context, opts Options) bool {
	now := opts.Now().UTC()
	if s.PendingSince.IsZero() {
		s.PendingSince = now
	}
	expired := now.Sub(s.PendingSince) >= 7*24*time.Hour
	if !expired && len(s.Pending) == 0 {
		for _, project := range opts.State.Projects {
			s.Pending = append(s.Pending, project.EnrollmentID)
		}
		if s.save(opts.store) != nil || len(s.Pending) == 0 {
			return true
		}
	}
	if !expired {
		s.Pending = sendStatus(ctx, opts, *s.Finish, s.Pending)
	}
	if expired || len(s.Pending) == 0 {
		s.Closed, s.Finish, s.Pending = true, nil, nil
	}
	if s.save(opts.store) != nil {
		return true
	}
	if expired {
		if dir, err := daemon.Dir(opts.StateDir); err == nil {
			log := daemon.NewLog(dir)
			log.Printf("history upload: dropped pending finish after 7 days")
			log.Close()
		}
	}
	return !s.Closed
}

func sendStatus(ctx context.Context, opts Options, event statusEvent, pending []string) []string {
	finish := event.Kind == "finished"
	body, err := json.Marshal(event)
	if err != nil {
		return pending
	}
	if !finish {
		for _, p := range opts.State.Projects {
			pending = append(pending, p.EnrollmentID)
		}
	}
	client := NewHTTPClient()
	defer client.CloseIdleConnections()
	timeout := 2 * time.Second
	if finish {
		timeout = 7 * time.Second
	}
	wait := 250 * time.Millisecond
	var refusedToken string
	for attempt := range 2 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return pending
			case <-time.After(wait):
			}
		}
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		fresh, token, err := opts.StatusAuth(attemptCtx, finish)
		if _, changed := errors.AsType[*AccountChangedError](err); changed || err == nil && fresh.Account != "" && fresh.Account != opts.Account {
			cancel()
			return pending
		}
		if err == nil && token != "" && fresh.Account == opts.Account {
			opts.State, opts.ReloadState = fresh, nil
			var wg sync.WaitGroup
			var mu sync.Mutex
			var retry []string
			var refused bool
			for _, id := range pending {
				_, project, reason, _, ok, _ := recheckRouteProject(opts, id, opts.Now())
				if !ok {
					if finish && strings.HasPrefix(reason, SkipProjectBlockedPrefix) {
						mu.Lock()
						retry = append(retry, id)
						mu.Unlock()
					}
					continue
				}
				wg.Go(func() {
					delay, code := postStatus(attemptCtx, client, opts, project.ProjectID, token, body)
					if !finish || !retryFinish(code, refusedToken != "" && token != refusedToken) {
						return
					}
					mu.Lock()
					defer mu.Unlock()
					if refusedToken == "" && (code == http.StatusUnauthorized || code == http.StatusForbidden) {
						refused = true
					}
					retry = append(retry, id)
					wait = max(wait, delay)
				})
			}
			wg.Wait()
			if refused {
				refreshCtx, stop := context.WithTimeout(ctx, timeout)
				opts.Transport.SignIn.Refused(refreshCtx, token)
				stop()
				refusedToken = token
			}
			pending = retry
		}
		cancel()
		if !finish || len(pending) == 0 {
			break
		}
	}
	return pending
}

func retryFinish(code int, refreshed bool) bool {
	switch code {
	case http.StatusForbidden:
		return !refreshed
	case http.StatusUnauthorized, http.StatusProxyAuthRequired, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}
	return code != http.StatusNoContent && code/100 != 4
}

func postStatus(ctx context.Context, client *http.Client, opts Options, projectID, token string, body []byte) (time.Duration, int) {
	endpoint := strings.TrimRight(opts.EndpointFor(projectID), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/historical/status", bytes.NewReader(body))
	if err != nil {
		return 0, http.StatusBadRequest
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "terma-history/"+opts.Version)
	req.Header.Set(sendas.ProjectHeader, projectID)
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0
	}
	_ = resp.Body.Close()
	return parseRetryAfter(resp.Header.Get("Retry-After"), time.Now(), 5*time.Second), resp.StatusCode
}

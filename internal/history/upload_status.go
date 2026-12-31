package history

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const unsupportedFinishDays = 30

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
	Unsupported  []string     `json:",omitempty"`
	PendingSince time.Time    `json:",omitzero"`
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
			if s.deliver(ctx, opts, 2) {
				return &s, s.PendingSince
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
		go sendStatus(ctx, opts, statusEvent{Kind: "started", ID: s.ID, Started: s.Started}, nil, 1)
	}
	return s
}

func (s *uploadStatus) snapshot(opts Options) (statusEvent, error) {
	e := statusEvent{ID: s.ID, Started: s.Started}
	err := opts.store.read(func(ctx context.Context, q queryer) error {
		for _, project := range opts.State.Projects {
			var done, failed int
			err := q.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE state='done'), count(*) FILTER (WHERE state='failed')
				FROM sessions WHERE enrollment=? AND updated_at_ns>=?`, project.EnrollmentID, s.Started.UnixNano()).Scan(&done, &failed)
			if err != nil {
				return err
			}
			e.Sent += done
			e.Failed += failed
		}
		return nil
	})
	return e, err
}

func (s *uploadStatus) planTotal(opts Options, works []*routeWork) *int {
	e, err := s.snapshot(opts)
	if err != nil {
		return nil
	}
	total := e.Sent + e.Failed
	for _, w := range works {
		total += len(w.upload)
		for _, sp := range w.resume {
			if f, failed := w.st.IsFailed(sp.key); !failed || f.FailedAt.Before(s.Started) {
				total++
			}
		}
	}
	return &total
}

func (s *uploadStatus) progress(ctx context.Context, opts Options, total *int) {
	now := opts.Now()
	if now.Sub(s.lastProgress) < time.Minute {
		return
	}
	s.lastProgress = now
	if e, err := s.snapshot(opts); err == nil {
		e.Kind, e.Total = "progress", total
		go sendStatus(ctx, opts, e, nil, 1)
	}
}

func (s *uploadStatus) finish(ctx context.Context, opts Options, sum *Summary, err error, p *progressWriter, total *int) bool {
	done, issues := opts.StatusOutcome(*sum, err, p.snapshot())
	e, readErr := s.snapshot(opts)
	if readErr != nil {
		s.PendingSince = opts.Now()
		return done
	}
	s.Issues = s.Issues || issues || e.Failed > 0 || sum.SkippedSegments[SkipRecordTooLarge] > 0 || sum.SkippedSessions[SkipRecordTooLarge] > 0
	if !done || ctx.Err() != nil {
		_ = s.save(opts.store)
		return false
	}
	e.Kind, e.Total, e.Issues = "finished", total, &s.Issues
	s.Finish = &e
	return s.deliver(ctx, opts, 2)
}

func (s *uploadStatus) deliver(ctx context.Context, opts Options, attempts int) bool {
	now := opts.Now().UTC()
	if s.PendingSince.IsZero() {
		s.PendingSince = now
	}
	days, unsupported := 7, len(s.Pending) == 0 && len(s.Unsupported) > 0
	if unsupported {
		days, attempts = unsupportedFinishDays, 1
	}
	expired := now.Sub(s.PendingSince) >= time.Duration(days)*24*time.Hour
	if !expired && len(s.Pending) == 0 && len(s.Unsupported) == 0 {
		for _, project := range opts.State.Projects {
			s.Pending = append(s.Pending, project.EnrollmentID)
		}
		if s.save(opts.store) != nil || len(s.Pending) == 0 {
			return true
		}
	}
	if !expired {
		s.Pending, s.Unsupported = sendStatus(ctx, opts, *s.Finish, slices.Concat(s.Pending, s.Unsupported), attempts)
	}
	if unsupported {
		s.Pending, s.Unsupported = nil, slices.Concat(s.Pending, s.Unsupported)
	}
	if expired || len(s.Pending) == 0 && len(s.Unsupported) == 0 {
		s.Closed, s.Finish, s.Pending, s.Unsupported = true, nil, nil, nil
	}
	if s.save(opts.store) != nil {
		return true
	}
	if expired {
		if dir, err := daemon.Dir(opts.StateDir); err == nil {
			log := daemon.NewLog(dir)
			log.Printf("history upload: dropped pending finish after %d days", days)
			log.Close()
		}
	}
	return len(s.Pending) > 0
}

func sendStatus(ctx context.Context, opts Options, event statusEvent, pending []string, attempts int) ([]string, []string) {
	var unsupported []string
	finish := event.Kind == "finished"
	body, err := json.Marshal(event)
	if err != nil {
		return pending, unsupported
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
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	wait := 250 * time.Millisecond
	for attempt := range attempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return pending, unsupported
			case <-time.After(wait):
			}
		}
		fresh, token, err := opts.StatusAuth(finish)
		if _, changed := errors.AsType[*AccountChangedError](err); changed || err == nil && fresh.Account != "" && fresh.Account != opts.Account {
			return pending, unsupported
		}
		if err == nil && token != "" && fresh.Account == opts.Account {
			opts.State, opts.ReloadState = fresh, nil
			var wg sync.WaitGroup
			var mu sync.Mutex
			var retry []string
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
					delay, code := postStatus(ctx, client, opts, project.ProjectID, token, body)
					if !finish || code != http.StatusNotFound && !retryFinish(code) {
						return
					}
					mu.Lock()
					defer mu.Unlock()
					if code == http.StatusNotFound {
						unsupported = append(unsupported, id)
						return
					}
					retry = append(retry, id)
					wait = max(wait, delay)
				})
			}
			wg.Wait()
			pending = retry
		}
		if !finish || len(pending) == 0 {
			break
		}
	}
	return pending, unsupported
}

func retryFinish(code int) bool {
	switch code {
	case http.StatusForbidden, http.StatusUnauthorized, http.StatusProxyAuthRequired, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}
	return code != http.StatusNoContent && code/100 != 4
}

const replyBodyWait = 500 * time.Millisecond

func postStatus(ctx context.Context, client *http.Client, opts Options, projectID, token string, body []byte) (time.Duration, int) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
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
	defer func() { _ = resp.Body.Close() }()
	code := resp.StatusCode
	if code/100 == 4 && !retryFinish(code) {
		stalled := time.AfterFunc(replyBodyWait, cancel)
		defer stalled.Stop()
		answer, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		if fromNetwork(code, sendas.IsWebPage(resp.Header.Get("Content-Type"), answer)) {
			return 0, 0
		}
	}
	return parseRetryAfter(resp.Header.Get("Retry-After"), time.Now(), 5*time.Second), code
}

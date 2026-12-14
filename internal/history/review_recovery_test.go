package history

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/miradorlabs/terma-cli/internal/agents"
)

func freezeThenCancel(t *testing.T, o Options) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressPlan {
			cancel()
		}
	}
	if _, err := Upload(ctx, o); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestReviewConvergesPerInventory(t *testing.T) {
	c := new(reviewCapture)
	src := numberedSessions("", 3, reviewNow)
	o := reviewOptions(t, c, src)
	o.Supervised = true
	o.ReviewRequest = uuid.NewString()
	src.files[2].Active = true
	freezeThenCancel(t, o)
	src.files[0].Active = true
	src.files[1].CompanionReadError = "not readable"
	for i := range 3 {
		sum, err := Upload(t.Context(), o)
		if err != nil || !sum.PendingReview || len(c.ends) > 0 {
			t.Fatal(i, sum, err)
		}
	}
	src.files[0].Active = false
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.PendingReview || sum.SentSessions != 1 {
		t.Fatal(sum, err)
	}
	requireClose(t, o, c, 2, 1, 1, 0, 0, 0, 0)
	if _, err := Upload(t.Context(), o); err != nil || len(c.ends) != 1 {
		t.Fatal(err, c.ends)
	}
}

func TestReviewEmptyRun(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 0, reviewNow))
	o.ReviewRequest = uuid.NewString()
	o.Supervised = true
	for range 2 {
		if _, err := Upload(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.ends) != 1 || len(c.markers) != 0 {
		t.Fatal(c.ends)
	}
	requireClose(t, o, c, 0, 0, 0, 0, 0, 0, 0)
	o.ReviewRequest = uuid.NewString()
	if _, err := Upload(t.Context(), o); err != nil || len(c.ends) != 2 || bytes.Equal(c.ends[0], c.ends[1]) {
		t.Fatal(err, c.ends)
	}
}

func TestReviewFrozenForegroundSkips(t *testing.T) {
	c := new(reviewCapture)
	src := numberedSessions("", 2, reviewNow)
	o := reviewOptions(t, c, src)
	freezeThenCancel(t, o)
	src.files[0].Active = true
	src.files = src.files[:1]
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 0 || len(c.ends) != 1 {
		t.Fatal(err, sum, c.ends)
	}
	requireClose(t, o, c, 2, 0, 2, 0, 0, 0, 0)
}

func TestReviewSealRechecksParent(t *testing.T) {
	src := numberedSessions("", 2, reviewNow)
	src.files[1].ParentSessionID = "s-01"
	path := filepath.Join(t.TempDir(), "session")
	at := src.files[0].ModTime
	writeAged(t, path, "before", at)
	src.files[0].Path = path
	c := new(reviewCapture)
	o := reviewOptions(t, c, src)
	o.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressSessionDone && ev.SessionID == "s-01" {
			if err := os.WriteFile(path, []byte("edited"), 0600); err != nil {
				t.Error(err)
			}
			if err := os.Chtimes(path, at, at); err != nil {
				t.Error(err)
			}
		}
	}
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 2 || len(c.markers) != 2 || c.markers[1] != "" {
		t.Fatal(err, sum, c.markers)
	}
	requireClose(t, o, c, 1, 0, 0, 0, 1, 0, 0)
}

func TestReviewResponseOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		ack, witness string
		want         disposition
	}{
		{"untracked", 200, "untracked", "", untracked}, {"no session", 200, "1", "0", untracked},
		{"denied", 400, "", "", failed}, {"missing witness", 200, "1", "", uncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &reviewCapture{respond: func(w http.ResponseWriter, n int) {
				w.Header().Set(reviewHeader, tc.ack)
				w.Header().Set(sessionHeader, tc.witness)
				w.WriteHeader(tc.status)
			}}
			o := reviewOptions(t, c, numberedSessions("", 1, reviewNow))
			if _, err := Upload(t.Context(), o); err != nil {
				t.Fatal(err)
			}
			counts := []uint32{1, 0, 0, 0, 0, 0, 0}
			counts[tc.want] = 1
			requireClose(t, o, c, counts...)
		})
	}
}

func TestReviewEndThrottleAndReplay(t *testing.T) {
	c := new(reviewCapture)
	c.endResponse = func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("Content-Encoding") != "" || r.ContentLength != 77 || r.Header.Get(reviewHeader) != "" {
			t.Error("wrong control request")
		}
		if n == 1 {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
			return
		}
		w.WriteHeader(204)
	}
	o := reviewOptions(t, c, numberedSessions("", 1, reviewNow))
	o.ReviewRequest = uuid.NewString()
	if sum, err := Upload(t.Context(), o); err != nil || sum.SentSessions != 1 || len(c.ends) != 1 {
		t.Fatal(err, sum, c.ends)
	}
	o.ReviewAllowed = func() bool { return true }
	for _, minutes := range []int{1, 3, 4} {
		o.Now = func() time.Time { return reviewNow.Add(time.Duration(minutes) * time.Minute) }
		if err := RetryHistoryEnd(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		if minutes == 1 && len(c.ends) != 1 {
			t.Fatal("ignored retry-after")
		}
	}
	if len(c.ends) != 2 || !bytes.Equal(c.ends[0], c.ends[1]) || len(c.markers) != 1 {
		t.Fatal(c.ends)
	}
}

func TestReviewParallelRanks(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 80, reviewNow))
	o.Workers = 4
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 80 {
		t.Fatal(sum, err)
	}
	for _, h := range c.markers {
		if !strings.Contains(h, "/80/1/0/1/") {
			t.Fatal(h)
		}
	}
	requireClose(t, o, c, 80, 80, 0, 0, 0, 0, 0)
}

func TestReviewNewSiblingBeforeSeal(t *testing.T) {
	src := numberedSessions("", 2, reviewNow)
	c := new(reviewCapture)
	o := reviewOptions(t, c, src)
	o.Progress = func(e ProgressEvent) {
		if e.Kind == ProgressPlan {
			extra := src.files[0]
			extra.SessionID = "new"
			extra.ParentSessionID = src.files[0].SessionID
			src.files = append(src.files, extra)
		}
	}
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 2 || len(c.markers) != 2 || c.markers[0] != "" || c.markers[1] == "" {
		t.Fatal(err, sum, c.markers)
	}
	requireClose(t, o, c, 2, 1, 0, 0, 1, 0, 0)
}

func TestReviewBlockedDiscoveryCannotSettle(t *testing.T) {
	src := numberedSessions("", 1, reviewNow)
	c := new(reviewCapture)
	o := reviewOptions(t, c, src)
	o.Supervised = true
	o.ReviewRequest = uuid.NewString()
	freezeThenCancel(t, o)
	original := o.Sources
	o.Sources = []agents.HistorySource{blockedReviewSource{src}}
	for range 4 {
		sum, err := Upload(t.Context(), o)
		if err != nil || !sum.PendingReview || len(c.ends) != 0 {
			t.Fatal(sum, err)
		}
	}
	o.Sources = original
	if _, err := Upload(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	requireClose(t, o, c, 1, 1)
}

type blockedReviewSource struct{ *stubHistorySource }

func (blockedReviewSource) DiscoverHistory(context.Context, agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	return nil, errors.New("offline")
}

func TestReviewUnmarkedPrefix(t *testing.T) {
	src := chunkedSession(4, reviewNow, "test")
	c := new(reviewCapture)
	o := reviewOptions(t, c, src)
	o.MaxReqBytes = 4096
	freezeThenCancel(t, o)
	o.ReviewUploads = false
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.respond = func(w http.ResponseWriter, n int) {
		if n == 2 {
			cancel()
		}
	}
	if _, err := Upload(ctx, o); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.respond = nil
	c.mu.Unlock()
	o.ReviewUploads = true
	if sum, err := Upload(t.Context(), o); err != nil || sum.SentSessions != 1 {
		t.Fatal(sum, err)
	}
	for _, hdr := range c.markers {
		if hdr != "" {
			t.Fatal(hdr)
		}
	}
	requireClose(t, o, c, 1, 0, 0, 0, 1)
}

func TestReviewBusyRelay(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 0, reviewNow))
	o.ReviewAllowed = func() bool { return true }
	c.endResponse = func(w http.ResponseWriter, _ *http.Request, n int) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(429)
	}
	if _, err := Upload(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	o.Now = func() time.Time { return reviewNow.Add(3 * time.Minute) }
	s, err := OpenStoreForUpload(o.StateDir, o.Account, o.Profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), "UPDATE review_runs SET failures=failures+1"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_ = RetryHistoryEnd(t.Context(), o)
	if time.Since(start) > 300*time.Millisecond || len(c.ends) != 1 {
		t.Fatal("busy ledger did not yield", len(c.ends))
	}
}

func TestReviewBackgroundTakesOverActiveSlot(t *testing.T) {
	src := numberedSessions("", 1, reviewNow)
	c := new(reviewCapture)
	o := reviewOptions(t, c, src)
	freezeThenCancel(t, o)
	o.Supervised = true
	o.ReviewRequest = uuid.NewString()
	src.files[0].Active = true
	if sum, err := Upload(t.Context(), o); err != nil || !sum.PendingReview || len(c.ends) != 0 {
		t.Fatal(err, sum, c.ends)
	}
	src.files[0].Active = false
	for range 2 {
		if sum, err := Upload(t.Context(), o); err != nil || sum.PendingReview || len(c.ends) != 1 {
			t.Fatal(err, sum, c.ends)
		}
	}
	requireClose(t, o, c, 1, 1)
}

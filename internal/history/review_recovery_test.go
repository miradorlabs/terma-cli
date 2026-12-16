//go:build historyupload_qa

package history

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestUploadV2InterruptedTerminal(t *testing.T) {
	for _, fixed := range []bool{true, false} {
		t.Run(map[bool]string{true: "fixed", false: "open"}[fixed], func(t *testing.T) {
			e, c, o := vectorFixture(t, "codex")
			vectorFile(e, "codex", readVectors(t).Codex[:2])
			o.PlanFirst = fixed
			o.ReviewSince = "1w"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.respond = func(w http.ResponseWriter, n int) {
				if n == 1 {
					cancel()
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}
			sum, err := Upload(ctx, o)
			if !errors.Is(err, context.Canceled) && !sum.Interrupted {
				t.Fatal("expected interruption", err)
			}
			c.mu.Lock()
			if len(c.markers) != 1 || c.markers[0] == "" || len(c.ends) != 0 {
				c.mu.Unlock()
				t.Fatal("missing terminal or early close")
			}
			c.mu.Unlock()
			o.Since = e.now.Add(time.Hour)
			sum, err = Upload(t.Context(), o)
			if err != nil || sum.SentSessions != 1 || len(c.ends) != 1 || len(c.markers) != 2 || c.markers[0] != c.markers[1] || c.bodies[0] != c.bodies[1] {
				t.Fatalf("recovery sent=%d requests=%d finishes=%d err=%v", sum.SentSessions, len(c.markers), len(c.ends), err)
			}
			requireEnd(t, c.ends[0], "codex", 1, 1, 0, 0, 0, 0, 0)
		})
	}
}

func TestUploadV2Held(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(map[bool]string{false: "pre-existing", true: "after freeze"}[after], func(t *testing.T) {
			e, c, o := vectorFixture(t, "codex")
			v := readVectors(t)
			vectorFile(e, "codex", v.Codex)
			o.PlanFirst = true
			if after {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				o.Progress = func(ev ProgressEvent) {
					if ev.Kind == ProgressPlan {
						cancel()
					}
				}
				_, _ = Upload(ctx, o)
				if len(c.ends) != 0 || len(c.markers) != 0 {
					t.Fatal("premature send")
				}
				o.Progress = nil
			}
			held := NewHeldSet()
			held.Add("codex", v.Root)
			o.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-a": held}}
			_, err := Upload(t.Context(), o)
			if err != nil || len(c.ends) != 1 || len(c.markers) != 0 {
				t.Fatalf("requests=%d finishes=%d err=%v", len(c.markers), len(c.ends), err)
			}
			if !after {
				requireEnd(t, c.ends[0], "codex", 0, 0, 0, 0, 0, 0, 1)
				return
			}
			requireEnd(t, c.ends[0], "codex", 1, 0, 1, 0, 0, 0, 0)
			path, err := DBPath(o.StateDir, o.Account, o.Profile)
			if err != nil {
				t.Fatal(err)
			}
			var reason string
			err = readLedger(t.Context(), path, func(tx *sql.Tx) error { return tx.QueryRow("SELECT reason FROM upload_v2_slots").Scan(&reason) })
			if err != nil || reason != "held_after_freeze" {
				t.Fatal("missing durable reason", err)
			}
		})
	}
}

func TestUploadV2ActivityOrder(t *testing.T) {
	for _, src := range []string{"codex", "claude"} {
		t.Run(src, func(t *testing.T) {
			e, c, o := vectorFixture(t, src)
			v := readVectors(t)
			home := v.Root
			lines := v.Codex
			if src == "claude" {
				home = "019b78a0-0000-7000-8000-000000000049"
				lines = v.Claude
			}
			path := vectorFile(e, src, lines)
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			newer := uuid.NewString()
			copyPath := filepath.Join(filepath.Dir(path), strings.Replace(filepath.Base(path), home, newer, 1))
			e.write(copyPath, strings.NewReplacer(home, newer, "T00:00:", "T00:01:").Replace(string(b)))
			b = []byte(strings.ReplaceAll(string(b), filepath.ToSlash(e.repoA), filepath.ToSlash(e.repoA)+"/"))
			i := strings.LastIndex(string(b), "T00:00:")
			if i < 0 {
				t.Fatal("missing fixture time")
			}
			e.write(path, string(b[:i])+strings.Replace(string(b[i:]), "T00:00:", "T00:02:", 1))
			old := e.now.Add(-48 * time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			o.Workers = 1
			sum, err := Upload(t.Context(), o)
			if err != nil || sum.SentSessions != 2 || len(c.markers) != 2 || len(c.ends) != 1 {
				t.Fatal("missing ranks", err)
			}
			if !strings.Contains(c.bodies[0], home) || !strings.Contains(c.markers[0], "/1/0/1/0/1/") || !strings.Contains(c.bodies[1], newer) {
				t.Fatal("last response did not lead")
			}
		})
	}
}

func TestUploadV2LostFinalAck(t *testing.T) {
	e, c, o := vectorFixture(t, "codex")
	vectorFile(e, "codex", readVectors(t).Codex[:2])
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.respond = func(w http.ResponseWriter, index int) {
		if index == 1 {
			cancel()
			panic(http.ErrAbortHandler)
		}
		w.Header().Del(reviewHeader)
		w.Header().Del(sessionHeader)
	}
	_, _ = Upload(ctx, o)
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 1 || len(c.ends) != 1 || len(c.markers) != 2 || c.markers[0] == "" || c.markers[0] != c.markers[1] || c.bodies[0] != c.bodies[1] {
		t.Fatal("terminal replay failed", err)
	}
	requireEnd(t, c.ends[0], "codex", 1, 0, 0, 0, 0, 1, 0)
}

func TestUploadV2FinishRetry(t *testing.T) {
	for _, initial := range []string{"503", "connection-lost", "204-no-ack", "400", "415", "404"} {
		t.Run(initial, func(t *testing.T) {
			e, c, o := vectorFixture(t, "codex")
			vectorFile(e, "codex", readVectors(t).Codex[:2])
			o.Supervised = true
			o.ReviewRequest = uuid.NewString()
			c.endResponse = func(w http.ResponseWriter, _ *http.Request, i int) {
				if i == 1 {
					switch initial {
					case "503":
						w.Header().Set("Retry-After", "10")
						w.WriteHeader(503)
					case "connection-lost":
						panic(http.ErrAbortHandler)
					case "204-no-ack":
						w.Header().Del(reviewHeader)
						w.WriteHeader(204)
					case "400":
						w.WriteHeader(400)
					case "415":
						w.WriteHeader(415)
					case "404":
						w.WriteHeader(404)
					}
					return
				}
				w.WriteHeader(204)
			}
			if _, err := Upload(t.Context(), o); err != nil || len(c.ends) != 1 || len(c.markers) != 1 {
				t.Fatal("first delivery", err)
			}
			wait := time.Second
			if initial == "503" {
				wait = 10 * time.Second
			}
			if initial == "404" {
				wait = time.Hour
			}
			o.Now = func() time.Time { return e.now.Add(wait - time.Millisecond) }
			if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 1 {
				t.Fatal("backoff", err)
			}
			o.Now = func() time.Time { return e.now.Add(24 * time.Hour) }
			o.ReviewAllowed = func() bool { return false }
			if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 1 {
				t.Fatal("authorization", err)
			}
			o.ReviewAllowed = func() bool { return true }
			if _, err := Upload(t.Context(), o); err != nil || len(c.markers) != 1 {
				t.Fatal("content replay", err)
			}
			if initial == "400" || initial == "415" {
				if len(c.ends) != 1 {
					t.Fatal("quarantine")
				}
				return
			}
			if len(c.ends) != 2 || string(c.ends[0]) != string(c.ends[1]) {
				t.Fatal("changed notice")
			}
			if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 2 {
				t.Fatal("duplicate after ACK", err)
			}
		})
	}
}

func TestUploadV2Overlap(t *testing.T) {
	e, c, o := vectorFixture(t, "claude")
	path := vectorFile(e, "claude", readVectors(t).Claude)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	for range 256 {
		name := uuid.NewString()
		e.write(filepath.Join(filepath.Dir(path), name+".jsonl"), strings.ReplaceAll(string(b), id, name))
	}
	sent, asked := make(chan struct{}), make(chan struct{})
	var reached atomic.Int32
	nextPage := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	c.before = func() {
		switch reached.Add(1) {
		case 65:
			close(nextPage)
		case 1:
			close(sent)
			select {
			case <-nextPage:
			case <-ctx.Done():
			}
			select {
			case <-asked:
			case <-ctx.Done():
			}
		}
	}
	lookups := 0
	o.Holdings = beforeLookup(func() {
		lookups++
		if lookups == 2 {
			close(asked)
			select {
			case <-sent:
			case <-ctx.Done():
			}
		}
	})
	o.Workers = 4
	sum, err := Upload(ctx, o)
	if err != nil || lookups != 2 || sum.SentSessions != 257 || len(c.ends) != 1 {
		t.Fatalf("pages=%d sent=%d err=%v", lookups, sum.SentSessions, err)
	}
	requireEnd(t, c.ends[0], "claude", 257, 257)
	ranks := map[string]bool{}
	for _, m := range c.markers {
		fields := strings.Split(m, "/")
		if len(fields) != 10 || fields[4] != "0" || ranks[fields[3]] {
			t.Fatal("invalid open-plan rank")
		}
		ranks[fields[3]] = true
	}
}

func TestUploadV2StalePermissionOnRetry(t *testing.T) {
	e, c, o := vectorFixture(t, "codex")
	vectorFile(e, "codex", readVectors(t).Codex[:2])
	o.Supervised = true
	o.ReviewRequest = uuid.NewString()
	c.endResponse = func(w http.ResponseWriter, _ *http.Request, i int) {
		if i == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}
	if _, err := Upload(t.Context(), o); err != nil || len(c.ends) != 1 {
		t.Fatal("first notice", err)
	}
	o.Now = func() time.Time { return e.now.Add(time.Minute) }
	competing := o.State.Projects[0]
	competing.EnrollmentID = "other"
	competing.ProjectID = "project-b"
	competing.Policy.ProjectID = competing.ProjectID
	o.State.Projects = append(o.State.Projects, competing)
	if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 1 {
		t.Fatal("obsolete route sent notice", err)
	}
}

func TestUploadV2GenerationRecovery(t *testing.T) {
	e, c, o := vectorFixture(t, "codex")
	vectorFile(e, "codex", readVectors(t).Codex[:2])
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.respond = func(_ http.ResponseWriter, n int) {
		if n == 1 {
			cancel()
			panic(http.ErrAbortHandler)
		}
	}
	_, _ = Upload(ctx, o)
	o.ReviewGeneration = "changed"
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 1 || len(c.markers) != 2 || c.markers[1] != "" || len(c.ends) != 0 {
		t.Fatalf("ordinary retry failed sent=%d posts=%d finishes=%d err=%v", sum.SentSessions, len(c.markers), len(c.ends), err)
	}
}

func TestUploadV2IncompleteDesktop(t *testing.T) {
	e, c, o := vectorFixture(t, "claude")
	o.PlanFirst = true
	path := vectorFile(e, "claude", readVectors(t).Claude)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	active := uuid.NewString()
	other := filepath.Join(filepath.Dir(path), active+".jsonl")
	e.write(other, strings.ReplaceAll(string(b), id, active))
	if err = os.Chtimes(other, e.now, e.now); err != nil {
		t.Fatal(err)
	}
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 1 || len(c.ends) != 0 {
		t.Fatalf("first pass sent=%d finishes=%d err=%v", sum.SentSessions, len(c.ends), err)
	}
	o.Now = func() time.Time { return e.now.Add(2 * time.Hour) }
	sum, err = Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 1 || len(c.ends) != 1 {
		t.Fatalf("recovery sent=%d finishes=%d err=%v", sum.SentSessions, len(c.ends), err)
	}
	for _, m := range c.markers {
		if m != "" && strings.Split(m, "/")[4] != "2" {
			t.Fatal("changed positive total")
		}
	}
}

func TestUploadV2ReauthorizeOpen(t *testing.T) {
	for _, supervised := range []bool{false, true} {
		e, c, o := vectorFixture(t, "codex")
		vectorFile(e, "codex", readVectors(t).Codex[:2])
		o.Supervised = supervised
		if supervised {
			o.ReviewRequest = uuid.NewString()
		}
		o.PlanFirst = true
		ctx, cancel := context.WithCancel(t.Context())
		o.Progress = func(ev ProgressEvent) {
			if ev.Kind == ProgressPlan {
				cancel()
			}
		}
		_, _ = Upload(ctx, o)
		cancel()
		if len(c.ends) != 0 || len(c.markers) != 0 {
			t.Fatal("premature send")
		}
		o.Progress = nil
		o.State.ConsentGeneration++
		sum, err := Upload(t.Context(), o)
		if err != nil || sum.SentSessions != 1 || len(c.markers) != 1 || len(c.ends) != 1 || sum.PendingReview {
			t.Fatalf("send after consent refresh sent=%d posts=%d ends=%d pending=%v err=%v", sum.SentSessions, len(c.markers), len(c.ends), sum.PendingReview, err)
		}
		path, err := DBPath(o.StateDir, o.Account, o.Profile)
		if err != nil {
			t.Fatal(err)
		}
		var parked int
		err = readLedger(t.Context(), path, func(tx *sql.Tx) error {
			return tx.QueryRow("SELECT count(*) FROM upload_v2_runs WHERE authority='' AND closed=0 AND notice IS NULL AND total=1").Scan(&parked)
		})
		if err != nil || parked != 1 {
			t.Fatal("old assignment still owns data", err)
		}
		if supervised {
			if _, err = Upload(t.Context(), o); err != nil || len(c.markers) != 1 || len(c.ends) != 1 {
				t.Fatal("reopened supervised request", err)
			}
		}
	}
}

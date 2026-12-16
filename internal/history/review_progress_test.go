//go:build historyupload_qa

package history

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type progressSource struct {
	*stubHistorySource
	read func(context.Context, string) error
}

func (s *progressSource) ReadHistory(ctx context.Context, f agents.HistoryFile, o agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if o.IncludeSupplemental && s.read != nil {
		if err := s.read(ctx, f.SessionID); err != nil {
			if errors.Is(err, errEmptyProgress) {
				return nil
			}
			return err
		}
	}
	return s.stubHistorySource.ReadHistory(ctx, f, o, emit)
}

var errEmptyProgress = errors.New("empty")

func progressFixture(t *testing.T, n int) (*progressSource, *reviewCapture, Options) {
	e, c, _ := vectorFixture(t, "claude")
	var files []agents.HistoryFile
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("s%04d", i)
		path := filepath.Join(e.home, id)
		e.write(path, id)
		files = append(files, agents.HistoryFile{SessionID: id, Path: path, ModTime: e.now.Add(-24*time.Hour - time.Duration(i)*time.Minute)})
	}
	s := &progressSource{stubHistorySource: sessionsSource("omp", e.repoA, e.now, files...)}
	o := captureOptions(e, c, s)
	o.Workers = 2
	return s, c, o
}

func TestUploadV2RollingSkip(t *testing.T) {
	s, c, o := progressFixture(t, 257)
	s.read = func(_ context.Context, id string) error {
		if id == "s0002" {
			return errEmptyProgress
		}
		return nil
	}
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 256 || sum.SkippedSessions[SkipEmptyAfterFilter] != 1 || len(c.ends) != 1 {
		t.Fatalf("sent=%d skipped=%v finishes=%d err=%v", sum.SentSessions, sum.SkippedSessions, len(c.ends), err)
	}
	requireEnd(t, c.ends[0], "omp", 257, 0, 1, 0, 256, 0, 0)
}

func TestUploadV2LateLookup(t *testing.T) {
	_, c, o := progressFixture(t, 257)
	calls := 0
	o.Holdings = checkerFunc(func(routing.Project) error {
		calls++
		if calls == 2 {
			return &api.Error{StatusCode: 503}
		}
		return nil
	})
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 256 || sum.SkippedSessions[SkipHoldingsFailed] != 1 || len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].Skipped != 1 || len(c.ends) != 0 {
		t.Fatalf("sent=%d skipped=%v issues=%v finishes=%d err=%v", sum.SentSessions, sum.SkippedSessions, sum.ProjectIssues, len(c.ends), err)
	}
	sum, err = Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 1 || len(c.bodies) != 257 || len(c.ends) != 1 || !strings.Contains(c.bodies[256], "s0257") {
		t.Fatalf("recovery sent=%d requests=%d finishes=%d err=%v", sum.SentSessions, len(c.bodies), len(c.ends), err)
	}
	requireEnd(t, c.ends[0], "omp", 257, 0, 0, 0, 257, 0, 0)
}

func TestUploadV2PartialResume(t *testing.T) {
	for _, desktop := range []bool{true, false} {
		for _, mode := range []string{"independent", "dependent", "fork", "org"} {
			t.Run(fmt.Sprintf("%s/desktop=%t", mode, desktop), func(t *testing.T) {
				s, c, o := progressFixture(t, 2)
				o.PlanFirst = desktop
				state := NewRouteState(o.Account, o.Profile, "enr-project-a", "project-a")
				state.MarkInProgress("omp", "s0001", o.Now().Add(-time.Hour), 1, 100, time.Time{})
				if err := SaveState(o.StateDir, state); err != nil {
					t.Fatal(err)
				}
				if mode == "dependent" || mode == "fork" {
					s.files[0].ParentSessionID = "s0002"
					s.files[0].OneWayParent = mode == "fork"
				}
				skip, want := SkipHoldingsFailed, 0
				refusal := &api.Error{StatusCode: 503}
				if mode == "independent" {
					want = 1
				}
				if mode == "org" {
					skip = SkipOrgAccessLost
					refusal = &api.Error{StatusCode: 403, Reason: api.ReasonOrgNotAccessible}
				}
				o.Holdings = checkerFunc(func(routing.Project) error { return refusal })
				var events []ProgressEvent
				o.Progress = func(ev ProgressEvent) { events = append(events, ev) }
				sum, err := Upload(t.Context(), o)
				if err != nil || sum.SentSessions != want || len(c.ends) != 0 || sum.SkippedSessions[skip] != 2-want || len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].Skipped != 2-want {
					t.Fatalf("sent=%d skipped=%v issues=%v finishes=%d err=%v", sum.SentSessions, sum.SkippedSessions, sum.ProjectIssues, len(c.ends), err)
				}
				if desktop {
					plan := checkPlanAccounting(t, events)
					if plan.Sessions != want || plan.ResumeSessions != want || want > 0 && (plan.HoldingsChecked || plan.SkippedSessions[skip] != 2-want) {
						t.Fatalf("partial plan=%+v", plan)
					}
				}
				o.Holdings = stubHoldings{}
				sum, err = Upload(t.Context(), o)
				if err != nil || sum.SentSessions != 2-want || len(c.bodies) != 2 || len(c.ends) != 1 {
					t.Fatalf("recovery sent=%d requests=%d ends=%d err=%v", sum.SentSessions, len(c.bodies), len(c.ends), err)
				}
			})
		}
	}
}

func TestUploadV2Fork(t *testing.T) {
	for _, mode := range []string{"serial", "delayed", "held"} {
		t.Run(mode, func(t *testing.T) {
			s, c, o := progressFixture(t, 3)
			s.files[0].ParentSessionID = "s0002"
			s.files[0].OneWayParent = true
			if mode == "serial" {
				o.Workers = 1
			}
			want := 3
			if mode == "held" {
				held := NewHeldSet()
				held.Add("omp", "s0002")
				o.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-a": held}}
				want = 2
			}
			peer := make(chan struct{})
			var settled, early atomic.Bool
			o.Progress = func(ev ProgressEvent) {
				if ev.Kind == ProgressSessionDone && ev.SessionID == "s0002" {
					settled.Store(true)
				}
			}
			s.read = func(ctx context.Context, id string) error {
				switch id {
				case "s0002":
					if mode == "delayed" {
						select {
						case <-peer:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
				case "s0001":
					early.Store(!settled.Load())
				case "s0003":
					close(peer)
				}
				return nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			sum, err := Upload(ctx, o)
			if err != nil || sum.SentSessions != want || len(c.ends) != 1 || early.Load() != (mode == "held") {
				t.Fatalf("sent=%d early=%v finishes=%d err=%v", sum.SentSessions, early.Load(), len(c.ends), err)
			}
			requireEnd(t, c.ends[0], "omp", uint32(want), 0, 0, 0, uint32(want), 0, uint32(3-want))
		})
	}
}

func TestUploadV2Refusal(t *testing.T) {
	for _, status := range []int{400, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			e, c, o := vectorFixture(t, "codex")
			o.State = twoOrgState(e.now, false)
			o.State.Profile = "default"
			o.Supervised = true
			o.ReviewRequest = uuid.NewString()
			v := readVectors(t)
			path := vectorFile(e, "codex", v.Codex[:2])
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			id := uuid.NewString()
			e.write(strings.Replace(path, v.Root, id, 1), strings.NewReplacer(e.repoA, e.repoB, confRemoteA, confRemoteB, v.Root, id).Replace(string(raw)))
			o.Holdings = stubHoldings{errByProject: map[string]error{"project-a": &api.Error{StatusCode: status}}}
			for i := range 2 {
				sum, err := Upload(t.Context(), o)
				if err != nil || sum.SentSessions != 1-i || len(c.ends) != 1 || len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].Retryable != (status == 503) || sum.PendingReview != (status == 503) {
					t.Fatalf("pass=%d pending=%v sent=%d issues=%v finishes=%d err=%v", i, sum.PendingReview, sum.SentSessions, sum.ProjectIssues, len(c.ends), err)
				}
			}
			o.Holdings = stubHoldings{}
			sum, err := Upload(t.Context(), o)
			if err != nil || sum.SentSessions != 1 || len(c.ends) != 2 || sum.PendingReview {
				t.Fatal("missing recovery", err)
			}
		})
	}
}

func TestUploadV2ClaudeInventory(t *testing.T) {
	for _, mode := range []string{"malformed", "empty", "metadata", "unsupported", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			e, c, o := vectorFixture(t, "claude")
			path := vectorFile(e, "claude", readVectors(t).Claude)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			e.write(path, map[string]string{"malformed": "{bad\n", "metadata": "{\"type\":\"api-request\",\"id\":\"req1\",\"params\":{}}\n", "unsupported": "{\"type\":\"summary\",\"summary\":\"text\"}\n", "mixed": "{bad\n" + string(raw)}[mode])
			for pass := range 2 {
				sum, err := Upload(t.Context(), o)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "malformed" || mode == "unsupported" {
					if len(c.ends) != 0 || sum.SkippedSessions[SkipUnreadable] != 1 || len(sum.DeferredItems) != 1 {
						t.Errorf("pass=%d skipped=%v finishes=%d", pass, sum.SkippedSessions, len(c.ends))
					}
					continue
				}
				if len(c.ends) != pass+1 {
					t.Fatalf("pass=%d skipped=%v finishes=%d", pass, sum.SkippedSessions, len(c.ends))
				}
				if mode == "mixed" {
					if pass == 0 {
						requireEnd(t, c.ends[pass], "claude", 1, 0, 0, 0, 1, 0, 0)
					}
					if len(c.markers) != 1 || c.markers[0] != "" {
						t.Fatal("unexpected tracked or repeated send")
					}
				} else {
					requireEnd(t, c.ends[pass], "claude", 0, 0, 0, 0, 0, 0, 0)
				}
			}
		})
	}
}

func TestUploadV2PagePeer(t *testing.T) {
	for _, abort := range []bool{false, true} {
		t.Run(fmt.Sprint(abort), func(t *testing.T) {
			s, c, o := progressFixture(t, 257)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			peer := make(chan struct{})
			s.read = func(ctx context.Context, id string) error {
				switch id {
				case "s0001":
					select {
					case <-peer:
					case <-ctx.Done():
						return ctx.Err()
					}
				case "s0257":
					if abort {
						cancel()
					}
					close(peer)
				}
				return nil
			}
			sum, err := Upload(ctx, o)
			select {
			case <-peer:
			default:
				t.Fatalf("peer blocked, sent=%d err=%v", sum.SentSessions, err)
			}
			if abort {
				if !errors.Is(err, context.Canceled) && !sum.Interrupted || len(c.ends) != 0 {
					t.Fatal("cancellation", err)
				}
			} else if err != nil || sum.SentSessions != 257 || len(c.ends) != 1 {
				t.Fatal("missing completion", err)
			}
		})
	}
}

func TestUploadV2PriorEmptyCache(t *testing.T) {
	e, _, o := vectorFixture(t, "claude")
	path := vectorFile(e, "claude", nil)
	e.write(path, "{bad\n")
	f := agents.HistoryFile{Path: path, SessionID: strings.TrimSuffix(filepath.Base(path), ".jsonl"), SourceSystem: "claude"}
	fp, ok := fingerprintHistoryFile(e.src, f)
	if !ok {
		t.Fatal("uncacheable")
	}
	digest, err := sourceDigest(t.Context(), e.src, f)
	if err != nil {
		t.Fatal(err)
	}
	fp.tokenHash = digest
	cache := newScanCache(o, e.now)
	cache.snapshot = map[string]scanCacheRow{scanCacheKey(f.SourceSystem, f.SessionID): {fp: fp, verified: true}}
	result := scanHistoryFile(t.Context(), e.src, f, newFamilyIndex([]agents.HistoryFile{f}), nil, o.attemptResolver(), func(bool) bool { return true }, cache)
	if cache.hits != 1 || result.skip != SkipUnreadable {
		t.Fatal("ambiguous cached empty result accepted", cache.hits, result.skip)
	}
}

func TestUploadV2EqualStatRetry(t *testing.T) {
	e, c, o := vectorFixture(t, "codex")
	path := vectorFile(e, "codex", readVectors(t).Codex[:2])
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(raw), "final prompt", "other prompt", 1)
	if changed == string(raw) || len(changed) != len(raw) {
		t.Fatal("fixture")
	}
	c.respond = func(w http.ResponseWriter, n int) {
		if n == 1 {
			if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
				t.Error(err)
			}
			old := e.now.Add(-24 * time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Error(err)
			}
			w.WriteHeader(503)
		}
	}
	sum, err := Upload(t.Context(), o)
	if err != nil || len(sum.ProjectIssues) != 1 || len(c.bodies) != 1 || len(c.ends) != 0 || sum.SentSessions != 0 || sum.SkippedSessions[SkipDeselected] != 1 {
		t.Fatalf("changed input on retry sent=%d posts=%d skips=%v err=%v", sum.SentSessions, len(c.bodies), sum.SkippedSessions, err)
	}
}

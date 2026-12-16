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

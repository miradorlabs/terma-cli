//go:build historyupload_qa

package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestUploadV2Outcome(t *testing.T) {
	v := readVectors(t)
	for _, tc := range []struct {
		name     string
		ack      func(http.Header)
		expected disposition
	}{
		{"old", func(h http.Header) { h.Del(reviewHeader); h.Del(sessionHeader) }, untracked},
		{"missing-witness", func(h http.Header) { h.Del(sessionHeader) }, uncertain},
		{"duplicate", func(h http.Header) { h.Add(reviewHeader, "2") }, uncertain},
		{"no-session", func(h http.Header) { h.Set(sessionHeader, "0") }, skipped},
		{"untracked", func(h http.Header) { h.Set(reviewHeader, "untracked"); h.Del(sessionHeader) }, untracked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, c, o := vectorFixture(t, "codex")
			vectorFile(e, "codex", v.Codex[:2])
			c.respond = func(w http.ResponseWriter, _ int) { tc.ack(w.Header()) }
			sum, err := Upload(t.Context(), o)
			if err != nil || sum.SentSessions != 1 || len(c.ends) != 1 || len(c.markers) != 1 || c.markers[0] == "" {
				t.Fatal("ordinary transfer failed", err)
			}
			want := []uint32{1, 0, 0, 0, 0, 0, 0}
			want[tc.expected] = 1
			requireEnd(t, c.ends[0], "codex", want...)
		})
	}
}

func TestUploadV2RealLoss(t *testing.T) {
	v := readVectors(t)
	for _, n := range []int{16383, 16384, 16385, 65536} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			e, c, o := vectorFixture(t, "codex")
			lines := slices.Clone(v.Codex)
			output := strings.Repeat("a", n)
			if n == 16385 {
				output = strings.Repeat("a", 16383) + "é"
			}
			lines[3] = bytes.Replace(lines[3], []byte(`"A"`), []byte(`"`+output+`"`), 1)
			vectorFile(e, "codex", lines)
			sum, err := Upload(t.Context(), o)
			if err != nil || sum.SentSessions != 1 || len(c.markers) != 1 || len(c.ends) != 1 {
				t.Fatal("ordinary transfer", err)
			}
			if n <= 16384 {
				if c.markers[0] == "" || !strings.Contains(c.bodies[0], output) {
					t.Fatal("lost intact result")
				}
				requireEnd(t, c.ends[0], "codex", 1, 1)
			} else {
				if c.markers[0] != "" || strings.Contains(c.bodies[0], output) {
					t.Fatal("unexpected clipped result handling")
				}
				requireEnd(t, c.ends[0], "codex", 1, 0, 0, 0, 1)
			}
		})
	}
	for _, tc := range []string{"damaged", "ambiguous", "duplicate", "bad-time", "filter", "unknown", "unknown-item", "changed-origin"} {
		t.Run(tc, func(t *testing.T) {
			e, c, o := vectorFixture(t, "codex")
			lines := slices.Clone(v.Codex)
			switch tc {
			case "bad-time":
				lines[3] = bytes.ReplaceAll(lines[3], []byte("2026-01-01T00:00:03.000Z"), []byte("bad"))
			case "filter":
				o.State.Projects[0].Policy.IncludeToolContent = false
			case "unknown-item":
				lines = append(lines, json.RawMessage(`{"type":"response_item","timestamp":"2026-01-01T00:00:07Z","payload":{"type":"unsupported"}}`))
			case "unknown":
				lines = append(lines, json.RawMessage(`{"type":"unsupported","timestamp":"2026-01-01T00:00:07Z"}`))
			case "changed-origin":
				o.Holdings = beforeLookup(func() {
					e.write(filepath.Join(e.repoA, ".git/config"), "[remote \"origin\"]\nurl = https://github.com/org-b/secret.git\n")
				})
			}
			path := vectorFile(e, "codex", lines)
			if tc == "ambiguous" {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				e.write(path, string(b)+`{"type":"response_item",`)
			}
			if tc == "damaged" {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				e.write(path, string(b)+`{"type":"response_item","payload":{"type":"message",`)
			}
			if tc == "duplicate" {
				duplicate := filepath.Join(e.home, ".codex/archived_sessions", filepath.Base(path))
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				e.write(duplicate, strings.Join(strings.Split(string(b), "\n")[:2], "\n")+"\n")
				newer := e.now.Add(-10 * time.Hour)
				if err := os.Chtimes(duplicate, newer, newer); err != nil {
					t.Fatal(err)
				}
			}
			sum, err := Upload(t.Context(), o)
			for _, m := range c.markers {
				if m != "" {
					t.Fatal("unreliable proof")
				}
			}
			if tc == "ambiguous" {
				if len(c.markers) != 0 || len(c.ends) != 0 {
					t.Fatal("ambiguous tail admitted")
				}
				return
			}
			if tc == "changed-origin" {
				if len(c.markers) > 0 {
					t.Fatal("stale route")
				}
				return
			}
			if err != nil || sum.SentSessions != 1 || len(c.ends) != 1 {
				t.Fatalf("sent=%d ends=%d err=%v", sum.SentSessions, len(c.ends), err)
			}
			requireEnd(t, c.ends[0], "codex", 1, 0, 0, 0, 1)
		})
	}
}

type beforeLookup func()

func (fn beforeLookup) Check(context.Context, routing.Project, []string) (HeldSet, error) {
	fn()
	return HeldSet{}, nil
}

func TestUploadV2PartitionAndReplay(t *testing.T) {
	e, c, _ := vectorFixture(t, "codex")
	v := readVectors(t)
	vectorFile(e, "codex", v.Codex)
	vectorFile(e, "claude", v.Claude)
	o := captureOptions(e, c, e.src, vectorSource(t, "claude"))
	o.ReviewRequest = uuid.NewString()
	o.Supervised = true
	c.endResponse = func(w http.ResponseWriter, r *http.Request, i int) {
		if i == 1 {
			w.Header().Set("Retry-After", "10")
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	}
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 2 || len(c.ends) != 2 || len(c.markers) != 2 {
		t.Fatalf("sent=%d ends=%d err=%v", sum.SentSessions, len(c.ends), err)
	}
	if bytes.Equal(c.ends[0][1:17], c.ends[1][1:17]) {
		t.Fatal("shared run")
	}
	for _, m := range c.markers {
		if !strings.Contains(m, "/1/0/1/0/1/") {
			t.Fatal("rank not scoped")
		}
	}
	o.Now = func() time.Time { return e.now.Add(11 * time.Second) }
	o.ReviewGeneration = "rotated"
	if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 2 {
		t.Fatal("stale retry", err)
	}
	o.ReviewGeneration = "fixture"
	o.Now = func() time.Time { return e.now.Add(2 * time.Minute) }
	if _, err := Upload(t.Context(), o); err != nil || len(c.ends) != 3 || !bytes.Equal(c.ends[0], c.ends[2]) || len(c.markers) != 2 {
		t.Fatal("replay", err)
	}
}

func TestUploadV2ChunkChain(t *testing.T) {
	e, c, o := vectorFixture(t, "codex")
	v := readVectors(t)
	lines := slices.Clone(v.Codex[:1])
	for i := range 80 {
		lines = append(lines, bytes.Replace(v.Codex[1], []byte("final prompt"), []byte(fmt.Sprintf("%d-%s", i, strings.Repeat("z", 9000))), 1))
	}
	vectorFile(e, "codex", lines)
	var chain [32]byte
	c.respond = func(w http.ResponseWriter, i int) {
		if i > 1 {
			w.Header().Set(sessionHeader, "0")
		}
	}
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 1 || len(c.markers) < 2 || len(c.ends) != 1 {
		t.Fatalf("chunks=%d err=%v", len(c.markers), err)
	}
	for i, m := range c.markers {
		parts := strings.Split(m, "/")
		leaf := nextChainHash([32]byte{}, c.paths[i], []byte(c.bodies[i]))
		chain = sha256.Sum256(append(chain[:], leaf[:]...))
		if len(parts) != 10 || parts[6] != fmt.Sprint(i) || (parts[7] == "1") != (i == len(c.markers)-1) || parts[9] != hex.EncodeToString(chain[:]) {
			t.Fatal("invalid chunk", i)
		}
	}
	requireEnd(t, c.ends[0], "codex", 1, 1)
}

func TestUploadV2PreterminalRestart(t *testing.T) {
	e, c, o := vectorFixture(t, "codex")
	v := readVectors(t)
	lines := slices.Clone(v.Codex[:1])
	for i := range 120 {
		lines = append(lines, bytes.Replace(v.Codex[1], []byte("final prompt"), []byte(fmt.Sprintf("%d-%s", i, strings.Repeat("z", 9000))), 1))
	}
	vectorFile(e, "codex", lines)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.respond = func(_ http.ResponseWriter, index int) {
		if index == 2 {
			cancel()
			panic(http.ErrAbortHandler)
		}
	}
	_, _ = Upload(ctx, o)
	c.mu.Lock()
	if len(c.markers) != 2 || !strings.Contains(c.markers[1], "/1/0/1/1/0/") || len(c.ends) != 0 {
		c.mu.Unlock()
		t.Fatal("expected interrupted prefix")
	}
	first := strings.Split(c.markers[0], "/")
	c.mu.Unlock()
	lines[1] = bytes.Replace(lines[1], []byte("zzzzz"), []byte("yyyyy"), 1)
	vectorFile(e, "codex", lines)
	o.ReviewGeneration = "rotated"
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 1 || len(c.markers) <= 3 || len(c.ends) != 1 {
		t.Fatalf("restart sent=%d chunks=%d ends=%d err=%v", sum.SentSessions, len(c.markers), len(c.ends), err)
	}
	for i, m := range c.markers[2:] {
		fields := strings.Split(m, "/")
		if len(fields) != 10 || !slices.Equal(fields[:5], first[:5]) || fields[5] != "2" || fields[6] != fmt.Sprint(i) {
			t.Fatalf("restart chunk %d did not advance attempt", i)
		}
	}
	if c.bodies[0] == c.bodies[2] {
		t.Fatal("reused stale payload")
	}
	requireEnd(t, c.ends[0], "codex", 1, 1, 0, 0, 0, 0, 0)
}

func TestUploadV2RouteStopped(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			e, c, o := vectorFixture(t, "claude")
			path := vectorFile(e, "claude", readVectors(t).Claude)
			buf, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			name := uuid.NewString()
			e.write(filepath.Join(filepath.Dir(path), name+".jsonl"), strings.ReplaceAll(string(buf), id, name))
			o.Workers = 1
			requests := 1
			if status == http.StatusNotFound {
				requests = 2
			}
			c.respond = func(w http.ResponseWriter, i int) {
				if i <= requests {
					w.WriteHeader(status)
				}
			}
			sum, err := Upload(t.Context(), o)
			if err != nil || len(sum.ProjectIssues) != 1 || len(c.markers) != requests || len(c.ends) != 0 {
				t.Fatalf("stop posts=%d ends=%d err=%v", len(c.markers), len(c.ends), err)
			}
			o.Transport.fallbackLegacy.Clear()
			if requests == 2 && c.markers[1] != "" {
				t.Fatal("legacy request marked")
			}
			sum, err = Upload(t.Context(), o)
			if err != nil || sum.SentSessions != 2 || len(c.ends) != 1 {
				t.Fatalf("recovery sent=%d err=%v", sum.SentSessions, err)
			}
			requireEnd(t, c.ends[0], "claude", 2, 1, 0)
		})
	}
}

type guardProbe func(context.Context, []string) error

func (probe guardProbe) Check(ctx context.Context, _ routing.Project, ids []string) (HeldSet, error) {
	return HeldSet{}, probe(ctx, ids)
}

func TestUploadV2HoldingsRouteRefresh(t *testing.T) {
	e, c, o := vectorFixture(t, "codex")
	vectorFile(e, "codex", readVectors(t).Codex[:2])
	rejected := false
	o.Holdings = guardProbe(func(ctx context.Context, ids []string) error {
		guard := ctx.Value(holdingsGuardKey{}).(*holdingsGuard)
		if err := guard.check(ctx, ids); err != nil {
			return err
		}
		e.write(filepath.Join(e.repoA, ".git/config"), "[remote \"origin\"]\nurl = https://github.com/org-b/other.git\n")
		err := guard.check(ctx, ids)
		rejected = err != nil
		return err
	})
	sum, err := Upload(t.Context(), o)
	if err != nil || !rejected || len(sum.ProjectIssues) == 0 || len(c.markers) != 0 || len(c.ends) != 0 {
		t.Fatalf("stale holding route allowed, rejected=%v err=%v", rejected, err)
	}
}

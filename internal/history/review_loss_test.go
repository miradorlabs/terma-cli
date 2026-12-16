package history

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func requireLossOutcome(t *testing.T, c *reviewCapture, lost bool) {
	t.Helper()
	if len(c.ends) != 1 || len(c.ends[0]) != 77 {
		t.Fatalf("missing end %x", c.ends)
	}
	body := c.ends[0]
	want := append([]byte{1}, body[1:17]...)
	var counts [7]uint32
	var ranks []byte
	if lost {
		counts[6] = 1
	} else {
		counts[0], counts[1] = 1, 1
		ranks = binary.BigEndian.AppendUint32(nil, 1)
	}
	for _, n := range counts {
		want = binary.BigEndian.AppendUint32(want, n)
	}
	digest := sha256.Sum256(ranks)
	want = append(want, digest[:]...)
	seals := 0
	for _, m := range c.markers {
		parts := strings.Split(m, "/")
		if len(parts) == 8 && parts[6] == "1" {
			seals++
		}
	}
	t.Logf("ordinary requests=%d terminal=%d end=%x", len(c.bodies), seals, body)
	if len(c.bodies) == 0 || seals != int(counts[1]) || !bytes.Equal(body, want) {
		t.Fatalf("unexpected end or seal, want %x", want)
	}
}

func TestOMPLossCannotSeal(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.Name() != "omp" {
			continue
		}
		for _, tc := range []struct {
			name, tail string
			companion  bool
		}{
			{"primary", "", false},
			{"truncated", `{"type":"message","id":"u2","message":{"role":"user","content":`, false},
			{"typed", `{"type":"message","id":"u2","message":{"role":"user","content":42}}`, false},
			{"companion", "", true},
			{"truncated_companion", `{"type":"message","message":`, true},
			{"typed_companion", `{"type":"message","message":42}`, true},
			{"bad_prefix", "unreadable", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e := newConfEnv(t, src, conformanceDrivers()[src.Name()])
				id := ompConfID("loss")
				path := ompConfPath(e, id)
				if tc.companion {
					ompConfSubagent(e, id, ompConfID("child"), e.repoA, e.repoA, "prompt", "reply", "brief", "brief", "child", "", "")
					path = filepath.Join(strings.TrimSuffix(path, ".jsonl"), "task-1.jsonl")
				} else {
					ompConfWrite(e, path, ompConfHeader(id, "2026-11-27T10:00:00Z", e.repoA, nil), ompConfUser("u1", "2026-11-27T10:00:01Z", "hello"), ompConfAssistant("a1", "2026-11-27T10:00:02Z", "resp-1", 11, "reply"))
				}
				if tc.tail != "" {
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					e.write(path, string(b)+tc.tail+"\n")
				}
				c := new(reviewCapture)
				srv := httptest.NewServer(c)
				defer srv.Close()
				st := conformanceRoutingState(e.now)
				st.Profile = "default"
				o := uploadOpts(e.stateDir, st, srv, e.now, src)
				o.Filter = confFilter()
				o.ConsentFor = selectedAgents(src.Name())
				o.ReviewUploads = true
				o.UserIDFor = func(routing.Project, string) string { return "person" }
				sum, err := Upload(t.Context(), o)
				if err != nil || sum.SentSessions != 1 {
					t.Fatal(err, sum)
				}
				requireLossOutcome(t, c, tc.tail != "")
			})
		}
		return
	}
	t.Fatal("OMP source not registered")
}

func TestReviewOversize(t *testing.T) {
	for _, kind := range []string{"fit", "drop"} {
		t.Run(kind, func(t *testing.T) {
			src := numberedSessions("", 1, reviewNow)
			text := strings.Repeat("size", 4096)
			extra := makeNativeSegment("claude", "s-01", "", text, reviewNow)
			if kind == "drop" {
				extra.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Attributes[1].Value.Value = extra.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Attributes[2].Value.Value
			}
			src.segments["s-01"] = append(src.segments["s-01"], extra)
			c := new(reviewCapture)
			o := reviewOptions(t, c, src)
			o.MaxReqBytes = 2048
			o.Transport.Compress = false
			sum, err := Upload(t.Context(), o)
			if err != nil || sum.SentSessions != 1 {
				t.Fatal(err, sum)
			}
			requireLossOutcome(t, c, kind == "drop")
			body := strings.Join(c.bodies, "")
			t.Logf("records=%d dropped=%d truncated stamp=%v", sum.SentRecords, sum.SkippedSegments[SkipRecordTooLarge], strings.Contains(body, semconv.TermaRecordTruncatedKey))
			if strings.Contains(body, text) || !strings.Contains(body, "PROMPT_s-01") || (kind == "fit") != strings.Contains(body, semconv.TermaRecordTruncatedKey) || (kind == "drop") != (sum.SkippedSegments[SkipRecordTooLarge] == 1) {
				t.Fatal(sum)
			}
		})
	}
}

func TestReviewRecordLoss(t *testing.T) {
	reg, sources := historySources(t)
	for _, src := range sources {
		kinds := []string{"typed", "truncated"}
		if src.Name() == "codex" {
			kinds = append(kinds, "truncated_message", "null_event")
		}
		if src.Name() == "pi" {
			kinds = append(kinds, "nested")
		}
		if src.Name() == "claude" {
			kinds = append(kinds, "usage")
		}
		for _, kind := range kinds {
			t.Run(src.Name()+"/"+kind, func(t *testing.T) {
				if !reg.IsSupported(src.Name()) {
					t.Skip("unsupported on this platform")
				}
				drv := conformanceDrivers()[src.Name()]
				e := newConfEnv(t, src, drv)
				s := drv.session(e, "BAD", e.repoA)
				files, err := src.DiscoverHistory(t.Context(), agents.HistoryDiscoverOptions{Now: e.now})
				if err != nil || len(files) != 1 {
					t.Fatal(err, len(files))
				}
				path := files[0].Path
				var tail string
				switch src.Name() {
				case "claude":
					tail = `{"type":"user","message":{"content":[{"type":"text","text":3}]}}`
				case "codex":
					tail = `{"type":"response_item","payload":{"type":"message","role":"user","content":false}}`
				case "copilot":
					tail = `{"type":"user.message","data":{"content":23}}`
				case "antigravity":
					tail = `{"type":"USER_INPUT","step_index":"bad"}`
				case "grok":
					tail = `{"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":9}}}}`
				case "muse":
					m := museConfLog{sid: s.id, seq: 100}
					m.run("r", map[string]any{"kind": "started", "prompt": 44})
					tail = m.lines[0]
				case "pi", "omp":
					tail = `{"type":"message","id":"bad","message":{"role":"user","content":false}}`
				case "opencode":
					db, err := sql.Open("sqlite", path)
					if err != nil {
						t.Fatal(err)
					}
					bad := "{\"role\":22}"
					if kind == "truncated" {
						bad = "{\"role\":"
					}
					_, err = db.ExecContext(t.Context(), "INSERT INTO message VALUES(?,?,?,?,?)", "bad", s.id, e.now.Add(-time.Hour).UnixMilli(), e.now.Add(-time.Hour).UnixMilli(), bad)
					if err != nil {
						t.Fatal(err)
					}
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatal("missing required typed-loss case")
				}
				switch kind {
				case "null_event":
					tail = `{"type":"event_msg","payload":null}`
				case "truncated_message":
					tail = `{"type":"event_msg","payload":{"type":"user_message","message":`
				case "nested":
					tail = `{"type":"message","id":"bad","message":{"role":"user","content":[{"type":"text","text":42}]}}`
				case "usage":
					tail = `{"type":"assistant","message":{"role":"assistant","model":"<synthetic>","usage":{"output_tokens":0}}}`
				}
				if tail != "" {
					b, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					tail += "\n"
					if kind == "truncated" {
						tail = "{\"type\":"
					}
					e.write(path, strings.TrimRight(string(b), "\n")+"\n"+tail)
				}
				c := new(reviewCapture)
				srv := httptest.NewServer(c)
				defer srv.Close()
				st := singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true)
				st.Profile = "default"
				o := uploadOpts(e.stateDir, st, srv, e.now, src)
				o.Filter = confFilter()
				o.ConsentFor = selectedAgents(src.Name())
				o.ReviewUploads = true
				o.UserIDFor = func(routing.Project, string) string { return "person" }
				if src.Name() == "codex" && kind == "truncated" {
					for _, review := range []bool{true, false} {
						o.ReviewUploads = review
						o.StateDir = t.TempDir()
						sum, err := Upload(t.Context(), o)
						if err != nil || sum.SentSessions != 0 || sum.SkippedSessions[SkipUnreadable] != 1 || len(c.bodies)+len(c.ends) != 0 {
							t.Fatalf("review=%t: unreadable Codex routing record escaped discovery: %+v err=%v", review, sum, err)
						}
					}
					return
				}
				sum, err := Upload(t.Context(), o)
				if err != nil || sum.SentSessions != 1 {
					t.Fatal(err, sum)
				}
				requireLossOutcome(t, c, kind != "usage")
			})
		}
	}
}

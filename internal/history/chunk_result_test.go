package history

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func resultFixture(t *testing.T, agent, tool, text string, denied bool) agents.HistorySegment {
	t.Helper()
	_, sources := historySources(t)
	for _, src := range sources {
		if src.Name() != agent {
			continue
		}
		sid := confID("result", 1)
		cwd := t.TempDir()
		const ts = "2026-12-01T00:00:00Z"
		var lines string
		if agent == "claude" {
			use := []any{map[string]any{"type": "tool_use", "id": "u", "name": tool, "input": map[string]string{"command": "qa"}}}
			extra := claudeConfLine{}
			if denied {
				extra["permissionDecision"] = map[string]string{"decision": "deny"}
			}
			lines = confLines(claudeConfAssistant(sid, cwd, ts, "req", "tool_use", 1, use), claudeConfUser(sid, cwd, ts, claudeConfResult("u", text), extra))
		} else {
			r := new(codexConfRollout)
			r.meta(sid, cwd, nil)
			if denied {
				r.add("event_msg", map[string]any{"type": "item_completed", "item": map[string]any{"type": "CommandExecution", "id": "u", "cwd": cwd, "command": []string{"qa"}, "status": "declined", "exit_code": 0, "formatted_output": text}})
			} else {
				r.call("u", tool, "qa").result("u", text)
			}
			lines = strings.Join(r.lines, "\n")
		}
		path := filepath.Join(cwd, "history.jsonl")
		if err := os.WriteFile(path, []byte(lines), 0600); err != nil {
			t.Fatal(err)
		}
		var result agents.HistorySegment
		err := src.ReadHistory(context.Background(), agents.HistoryFile{Path: path, SessionID: sid}, agents.HistoryReadOptions{}, func(s agents.HistorySegment) error {
			for _, rl := range s.NativeLogs.GetResourceLogs() {
				for _, sl := range rl.ScopeLogs {
					for _, lr := range sl.LogRecords {
						if s.Result != nil && matchesResult(sl, lr, s.Result) {
							result = s
						}
					}
				}
			}
			return nil
		})
		if err != nil || result.Result == nil {
			t.Fatalf("missing %s result, error %v", agent, err)
		}
		return result
	}
	t.Fatal("agent not found")
	return agents.HistorySegment{}
}

func fixtureRecord(t *testing.T, seg agents.HistorySegment) *logspb.LogRecord {
	t.Helper()
	sl := seg.NativeLogs.ResourceLogs[0].ScopeLogs[0]
	for _, lr := range sl.LogRecords {
		if matchesResult(sl, lr, seg.Result) {
			return lr
		}
	}
	t.Fatal("no native result")
	return nil
}

func resultWire(t *testing.T, seg agents.HistorySegment, filter *relay.ContentFilter, policy config.Policy) ([]*logspb.LogRecord, []byte, int) {
	t.Helper()
	stamp := relay.StampOptions{Version: "qa", ProjectID: "project", Checkout: relay.CheckoutInfo{Branch: "qa-branch", Cwd: seg.Cwd}}
	prepared, _ := PrepareSegment(seg, filter, policy, stamp)
	var records []*logspb.LogRecord
	var wire []byte
	w := NewChunkWriter(0, func(ch Chunk) error {
		if len(ch.Body) > MaxRequestBytes {
			t.Fatal("over request limit")
		}
		wire = append(wire, ch.Body...)
		var logs logspb.LogsData
		if err := proto.Unmarshal(ch.Body, &logs); err != nil {
			return err
		}
		for _, rl := range logs.ResourceLogs {
			attrs := rl.Resource.Attributes
			if !uniqueValue(attrs, semconv.TermaSessionHistoricalKey).GetBoolValue() || uniqueValue(attrs, semconv.MiradorProjectIDKey).GetStringValue() != "project" {
				t.Error("missing resource stamp")
			}
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					if !uniqueValue(lr.Attributes, semconv.TermaSessionHistoricalKey).GetBoolValue() {
						t.Error("missing history stamp")
					}
					if matchesResult(sl, lr, seg.Result) {
						records = append(records, lr)
					}
				}
			}
		}
		return nil
	})
	if err := w.AddPrepared(prepared); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	return records, wire, w.Dropped()
}

func TestNativeResultPermissions(t *testing.T) {
	var table struct {
		Permissions []struct{ Tools, Prompts bool }
		Vectors     []struct {
			Agent, Case, Scope string
			Tools              []string `json:"tool_name"`
			Success            []any
			Allow              []bool
		}
	}
	data, err := os.ReadFile("testdata/vectors-55-content.json")
	if err != nil || json.Unmarshal(data, &table) != nil || len(table.Vectors) == 0 || len(table.Permissions) != 4 {
		t.Fatal("incomplete permission fixture")
	}
	filter := confFilter()
	for _, v := range table.Vectors {
		t.Run(v.Agent+"/"+v.Case, func(t *testing.T) {
			const canary = "result-only-🦉"
			seg := resultFixture(t, v.Agent, "exec_command", canary, v.Scope == "cli")
			lr := fixtureRecord(t, seg)
			kept := lr.Attributes[:0]
			for _, kv := range lr.Attributes {
				if kv.Key != "tool_name" && kv.Key != "success" {
					kept = append(kept, kv)
				}
			}
			for _, name := range v.Tools {
				kept = append(kept, confKV("tool_name", name))
			}
			for _, value := range v.Success {
				kv := confKV("success", fmt.Sprint(value))
				if b, ok := value.(bool); ok {
					kv.Value.Value = &commonpb.AnyValue_BoolValue{BoolValue: b}
				}
				kept = append(kept, kv)
			}
			lr.Attributes = kept
			before := proto.CloneOf(seg.NativeLogs)
			for i, p := range table.Permissions {
				records, wire, drops := resultWire(t, seg, filter, config.Policy{IncludePrompts: p.Prompts, IncludeToolContent: p.Tools})
				if len(records) != 1 || drops != 0 {
					t.Fatal("metadata lost")
				}
				got := uniqueValue(records[0].Attributes, seg.Result.WireKey).GetStringValue()
				if (got == canary) != v.Allow[i] || bytes.Count(wire, []byte(canary)) != map[bool]int{true: 1}[v.Allow[i]] || bytes.Contains(wire, []byte(semconv.GenAIToolCallResultKey)) {
					t.Errorf("permission %d leaked or lost text, got length %d", i, len(got))
				}
				if !proto.Equal(seg.NativeLogs, before) {
					t.Fatal("source mutated")
				}
			}
		})
	}
}

func TestNativeResultConflicts(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		for _, which := range []string{"nil", "zero", "duplicate", "event", "scope", "collision"} {
			t.Run(agent+"/"+which, func(t *testing.T) {
				const marker = "result-only"
				seg := resultFixture(t, agent, "shell", marker, false)
				filter := confFilter()
				lr := fixtureRecord(t, seg)
				switch which {
				case "nil":
					filter = nil
				case "zero":
					filter = &relay.ContentFilter{}
				case "duplicate":
					lr.Attributes = append(lr.Attributes, confKV(seg.Result.InternalKey, marker))
				case "event":
					lr.Attributes = append(lr.Attributes, confKV("event.name", "other"))
				case "scope":
					seg.NativeLogs.ResourceLogs[0].ScopeLogs[0].Scope.Name = "other"
				case "collision":
					lr.Attributes = append(lr.Attributes, confKV(seg.Result.WireKey, marker))
				}
				_, wire, dropped := resultWire(t, seg, filter, config.DefaultPolicy())
				if dropped != 0 || bytes.Contains(wire, []byte(marker)) || bytes.Contains(wire, []byte(semconv.GenAIToolCallResultKey)) {
					t.Fatal("ambiguous result escaped")
				}
			})
		}
	}
}

func TestNativeResultFidelityAndLoss(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		for _, n := range []int{16383, 16384, 16385, 16388, 300000, MaxRequestBytes - 2048, MaxRequestBytes + 4000} {
			t.Run(fmt.Sprintf("%s/%d", agent, n), func(t *testing.T) {
				text := strings.Repeat("x", n-5) + "🦉Z"
				if n > MaxRequestBytes {
					text = `{"value":"` + text + `"}`
				}
				seg := resultFixture(t, agent, "shell", text, false)
				lr := fixtureRecord(t, seg)
				label := strings.Repeat("label", 128)
				lr.Attributes = append(lr.Attributes, confKV("long-label", label))
				recs, wire, drops := resultWire(t, seg, confFilter(), config.DefaultPolicy())
				if drops != 0 || len(recs) != 1 || !bytes.Contains(wire, []byte("qa-branch")) {
					t.Fatal("missing metadata")
				}
				got := uniqueValue(recs[0].Attributes, seg.Result.WireKey).GetStringValue()
				marked := uniqueValue(recs[0].Attributes, semconv.TermaRecordTruncatedKey).GetBoolValue()
				if marked != (n > MaxRequestBytes) || !marked && text != got || marked && (!strings.HasSuffix(got, truncatedSuffix) || !utf8.ValidString(got) || !strings.HasPrefix(text, strings.TrimSuffix(got, truncatedSuffix))) {
					t.Fatalf("length %d, marked %t", len(got), marked)
				}
				for _, key := range []string{"long-label", "arguments", "tool_input", "call_id", "tool_use_id"} {
					if !proto.Equal(uniqueValue(lr.Attributes, key), uniqueValue(recs[0].Attributes, key)) {
						t.Errorf("changed %s", key)
					}
				}
				t.Logf("source=%d result=%d combined_wire=%d marked=%t", len(text), len(got), len(wire), marked)
			})
		}
		seg := resultFixture(t, agent, "shell", "kept-after-drop", false)
		lr := fixtureRecord(t, seg)
		drop := proto.CloneOf(lr)
		drop.Attributes = append(drop.Attributes, confKV("protected_id", strings.Repeat("x", MaxRequestBytes)))
		seg.NativeLogs.ResourceLogs[0].ScopeLogs[0].LogRecords = []*logspb.LogRecord{drop, lr}
		recs, _, drops := resultWire(t, seg, confFilter(), config.DefaultPolicy())
		if drops != 1 || len(recs) != 1 || uniqueValue(recs[0].Attributes, seg.Result.WireKey).GetStringValue() != "kept-after-drop" {
			t.Fatal("unfittable result disrupted following record")
		}
	}
}

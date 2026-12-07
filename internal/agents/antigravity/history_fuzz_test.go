package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func FuzzAntigravityHistoryReplay(f *testing.F) {
	for _, name := range []string{"transcript_turns.jsonl", "t3_acp_transcript_content.jsonl", "transcript_subagent_child.jsonl"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(string(b), []byte(`title: "made-up title"`), true)
		f.Add(string(b[:len(b)/2]), []byte(nil), false)
	}
	f.Add(`{"step_index":0,"type":"USER_INPUT","created_at":"1970-01-01T00:00:00Z","content":"p"}`+"\n"+replyLine(1), []byte(`title: "t"`), true)
	f.Add(`{"step_index":0,"type":"USER_INPUT","created_at":"2262-04-11T23:47:16.854775807Z","content":"p"}`+"\n"+callLine(1, readCall("a.txt"))+"\n"+resultLine(2), []byte(nil), false)
	f.Add(`{"step_index":0,"type":"USER_INPUT","created_at":"9999-12-31T23:59:59Z","content":"p"}`+"\n"+`{"step_index":-1,"type":"PLANNER_RESPONSE"}`+"\n{not json\n"+resultLine(3), []byte("title: \"\xff\""), true)

	home := f.TempDir()
	appData := filepath.Join(home, ".gemini", "antigravity-cli")
	transcript := filepath.Join(appData, "brain", histA, ".system_generated", "logs", antigravityTranscriptName)
	annotation := filepath.Join(appData, "annotations", histA+".pbtxt")
	for _, dir := range []string{filepath.Dir(transcript), filepath.Dir(annotation)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			f.Fatal(err)
		}
	}
	var entry, all []byte
	entry = protowire.AppendTag(entry, 1, protowire.BytesType)
	entry = protowire.AppendString(entry, histA)
	entry = protowire.AppendTag(entry, 2, protowire.BytesType)
	entry = protowire.AppendBytes(entry, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{{folder: home}}}))
	all = protowire.AppendTag(all, 1, protowire.BytesType)
	all = protowire.AppendBytes(all, entry)
	if err := os.WriteFile(filepath.Join(appData, antigravitySummariesName), all, 0o644); err != nil {
		f.Fatal(err)
	}
	file := agents.HistoryFile{Path: transcript, SessionID: histA, SourceSystem: "antigravity"}

	f.Fuzz(func(t *testing.T, body string, title []byte, titled bool) {
		if err := os.WriteFile(transcript, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(annotation); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if titled {
			if err := os.WriteFile(annotation, title, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		estimate := 0
		if err := (Agent{}).ReadHistory(context.Background(), file, agents.HistoryReadOptions{}, func(seg agents.HistorySegment) error {
			estimate += seg.RecordCount
			return nil
		}); err != nil {
			t.Fatalf("pass 1: %v", err)
		}
		var last uint64
		sent := 0
		if err := (Agent{}).ReadHistory(context.Background(), file, agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: func(string, string, bool) bool { return true }}, func(seg agents.HistorySegment) error {
			if _, err := proto.Marshal(seg.SupplementalLogs); err != nil {
				t.Fatalf("segment does not encode: %v", err)
			}
			for _, rl := range seg.SupplementalLogs.GetResourceLogs() {
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						if lr.GetTimeUnixNano() <= last {
							t.Fatalf("record %d at %d is not after %d", sent, lr.GetTimeUnixNano(), last)
						}
						last = lr.GetTimeUnixNano()
						sent++
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("pass 2: %v", err)
		}
		if estimate < sent {
			t.Fatalf("pass 1 counted %d, fewer than pass 2 sent: %d", estimate, sent)
		}
	})
}

func TestAntigravityStepTimeIgnoresTimesOutsideUnixNanos(t *testing.T) {
	for at, valid := range map[string]bool{
		"2026-11-20T16:00:00Z":           true,
		"1970-01-01T00:00:00Z":           false,
		"1500-01-01T00:00:00Z":           false,
		"1677-09-21T00:12:43.145224191Z": false,
		"2262-04-11T23:47:16.854775807Z": false,
		"9999-12-31T23:59:59Z":           false,
	} {
		if got := antigravityStepTime(antigravityStep{CreatedAt: at}); got.IsZero() == valid {
			t.Errorf("%s: kept = %v, want %v", at, !got.IsZero(), valid)
		}
	}
}

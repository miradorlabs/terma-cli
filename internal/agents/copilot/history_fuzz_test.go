package copilot

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func FuzzCopilotHistoryReplay(f *testing.F) {
	cwd := "/work/app"
	f.Add(fxBasic(cwd).text(), "id: "+fxSession+"\ncwd: /work/app\nname: seed\n")
	j := fxBasic(cwd)
	j.tool("t1", "apply_patch", "*** Begin Patch\n*** Add File: a.go\n+x\n*** End Patch\n", map[string]any{"success": true})
	j.ev("subagent.started", map[string]any{"toolCallId": "t1", "agentName": "x"}, fxAgent("a1"))
	j.usage("e", 1, "s1", "sub-agent", 1, 1, fxAgent("a1")).ev("session.info", map[string]any{"infoType": "fork", "message": fxForkMsg(fxOther, `n"a`, fxSession, "", "")})
	j.ev("session.error", map[string]any{"statusCode": 500}).ev("session.context_changed", map[string]any{"cwd": "/tmp/x", "pendingGitContext": true})
	f.Add(j.text(), "")
	f.Add("{\"type\":\"user.message\",\"data\":{\"content\":\"\\ud800\"}}\n{\"type\":\"assistant.message\",\"data\":null}\n{]\n", "name: [")
	f.Fuzz(func(t *testing.T, events, workspace string) {
		home := t.TempDir()
		dir := filepath.Join(home, "session-state", fxSession)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, copilotEventsName), []byte(events), 0o600); err != nil {
			t.Fatal(err)
		}
		if workspace != "" {
			if err := os.WriteFile(filepath.Join(dir, copilotWorkspaceName), []byte(workspace), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		file := agents.HistoryFile{SourceSystem: name, SessionID: fxSession, Path: filepath.Join(dir, copilotEventsName)}
		root := filepath.Join(home, "session-state")
		var counts []int
		err1 := readCopilotHistory(context.Background(), root, file, agents.HistoryReadOptions{}, func(s agents.HistorySegment) error {
			counts = append(counts, s.RecordCount)
			return nil
		})
		i := 0
		err2 := readCopilotHistory(context.Background(), root, file, agents.HistoryReadOptions{IncludeSupplemental: true}, func(s agents.HistorySegment) error {
			if i >= len(counts) || counts[i] != s.RecordCount {
				t.Fatalf("segment %d: pass 2 counted %d, pass 1 %v", i, s.RecordCount, counts)
			}
			i++
			n := 0
			if s.NativeTraces != nil {
				if _, err := proto.Marshal(s.NativeTraces); err != nil {
					t.Fatalf("traces do not marshal: %v", err)
				}
				for _, sp := range fxSpans(s) {
					n++
					if len(sp.GetTraceId()) != 16 || len(sp.GetSpanId()) != 8 || isZero(sp.GetTraceId()) || isZero(sp.GetSpanId()) {
						t.Fatalf("bad ids on %s", sp.GetName())
					}
					if sp.GetEndTimeUnixNano() < sp.GetStartTimeUnixNano() {
						t.Fatalf("%s ends before it starts", sp.GetName())
					}
				}
			}
			if s.SupplementalLogs != nil {
				if _, err := proto.Marshal(s.SupplementalLogs); err != nil {
					t.Fatalf("logs do not marshal: %v", err)
				}
				n += len(fxLogs(s))
			}
			if n != s.RecordCount {
				t.Fatalf("segment carries %d records, counted %d", n, s.RecordCount)
			}
			return nil
		})
		if (err1 == nil) != (err2 == nil) || err2 == nil && i != len(counts) {
			t.Fatalf("passes disagree: %v / %v, %d of %d segments", err1, err2, i, len(counts))
		}
	})
}

func isZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

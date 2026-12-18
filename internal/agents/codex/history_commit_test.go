package codex

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestHistoryCommitMove(t *testing.T) {
	p := codexHistoryParser{cwd: t.TempDir(), sessionID: "s"}
	raw := []byte(`{"item":{"changes":{"old.txt":{"type":"update","move_path":"new.txt"}}}}`)
	for _, status := range []string{"failed", "completed"} {
		if err := p.emitFileChange(raw, status, status, codexPendingCall{}, -1, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.segGit) != 1 || !slices.Equal(p.segGit[0].Edits, []string{"old.txt", "new.txt"}) {
		t.Fatalf("edits: %+v", p.segGit)
	}
}

func TestHistoryCommitWorkdir(t *testing.T) {
	repo := initCodexOriginRepo(t, "orchard", "https://example.com/orchard.git")
	sub := filepath.Join(repo, "seeds")
	nested := filepath.Join(sub, "nested")
	if err := os.MkdirAll(filepath.Join(nested, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir     string
		allowed bool
	}{
		{".", true}, {repo, true}, {workPath("repo-b"), false}, {"link/..", false}, {" . ", false},
		{sub, true}, {"seeds", true}, {fileURL(sub), true}, {nested, false}, {"seeds/nested", false},
		{fileURL(repo) + "?ambiguous", false}, {fileURL(sub) + "/%2e%2e/seeds", false}, {"seeds/../seeds", false},
		{"file://", false}, {"file:///link/%2e%2e", false},
	} {
		for _, event := range []bool{true, false} {
			args := jsonText(map[string]string{"cmd": "git commit", "workdir": tc.dir})
			lines := []string{
				`{"type":"session_meta","payload":{"cwd":` + jsonText(repo) + `}}`,
				shortCommand("local", "LOCAL"),
				`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"cmd","arguments":` + jsonText(args) + `}}`,
			}
			if event {
				lines = append(lines, `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"cmd","command":["git","commit"],"status":"completed","exit_code":0,"aggregated_output":"[main 123abcd] Bird"}}}`)
			}
			lines = append(lines, `{"type":"response_item","payload":{"type":"function_call_output","call_id":"cmd","output":"Process exited with code 0\nOutput:\n[main 123abcd] Bird"}}`)
			file := agents.HistoryFile{SessionID: "sess-orphan", Path: writeCodexRollout(t, t.TempDir(), "rollout-dir.jsonl", strings.Join(lines, "\n"), 0600)}
			wantGit := 0
			if tc.allowed {
				wantGit++
			}
			for _, scan := range []bool{true, false} {
				got := readCodexShapes(t, file, false, scan)
				if len(got) != 1 || got[0].RecordCount != 3 {
					t.Errorf("dir=%q event=%t scan=%t expected 3 records, got %+v", tc.dir, event, scan, got)
				}
			}
			segs, wire := readCodexLines(t, lines)
			if len(segs) != 1 || len(segs[0].Git) != wantGit || !strings.Contains(wire, "Bird") {
				t.Errorf("dir=%q event=%t wrong Git or wire evidence", tc.dir, event)
			}
		}
	}
}

func TestHistoryCommitQuiet(t *testing.T) {
	p := codexHistoryParser{cwd: workPath("repo")}
	p.recordCommit(`{"cmd":"git commit -qm bird"}`, "Process exited with code 0\nOutput:\n", time.Now())
	if len(p.segGit) != 1 {
		t.Fatal("lost quiet commit")
	}
}

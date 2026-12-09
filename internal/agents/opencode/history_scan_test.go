//go:build !windows

package opencode

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type ocSegShape struct {
	Cwd         string
	RecordCount int
}

func readOpenCodeShapes(t *testing.T, path, sid string, opts agents.HistoryReadOptions) []ocSegShape {
	t.Helper()
	var shapes []ocSegShape
	err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{
		SourceSystem: name,
		SessionID:    sid,
		Path:         path,
	}, opts, func(seg agents.HistorySegment) error {
		if opts.ScanOnly && (seg.NativeLogs != nil || seg.NativeTraces != nil || seg.SupplementalLogs != nil) {
			t.Fatalf("ScanOnly emitted protobuf payloads: logs=%v traces=%v supp=%v", seg.NativeLogs != nil, seg.NativeTraces != nil, seg.SupplementalLogs != nil)
		}
		shapes = append(shapes, ocSegShape{Cwd: seg.Cwd, RecordCount: seg.RecordCount})
		return nil
	})
	if err != nil {
		t.Fatalf("ReadHistory(%s, opts=%+v): %v", sid, opts, err)
	}
	return shapes
}

func TestOpenCodeScanOnlyMatchesFullRead(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "opencode.db")
	fx := newFixture(t, path, "PRAGMA journal_mode=MEMORY", ddlV1, ddlV2a, ddlV2bExtra)
	skillDir := "/home/u/.opencode/skills/rel-skill"

	fx.exec("BEGIN")
	fx.v1Session("ses_v1_scan", "", skillDir, "Real V1 Title", t0)
	fx.v1Msg("ses_v1_scan", "v1-u1", t0+10, userMsg(t0+10))
	fx.v1Part("ses_v1_scan", "v1-u1", "v1-pu1", t0+10, obj{"type": "text", "text": "<skill><name>v1-prompt-skill</name></skill> run"})
	fx.v1Msg("ses_v1_scan", "v1-a1", t0+20, asstMsg("v1-u1", skillDir, t0+20, nil))
	fx.v1Part("ses_v1_scan", "v1-a1", "v1-p-text-badstate", t0+21, obj{"type": "text", "text": "thinking", "state": "not-an-object"})
	fx.v1Part("ses_v1_scan", "v1-a1", "v1-p-badtool", t0+22, obj{"type": "tool", "callID": "c-bad", "tool": "bash", "state": "bad"})
	fx.v1Part("ses_v1_scan", "v1-a1", "v1-p-skill", t0+23, obj{"type": "tool", "callID": "c-sk", "tool": "read", "state": obj{"status": "completed", "input": obj{"path": "SKILL.md"}, "output": "# Skill"}})
	fx.v1Part("ses_v1_scan", "v1-a1", "v1-p-skill-err", t0+24, obj{"type": "tool", "callID": "c-ske", "tool": "read", "state": obj{"status": "error", "input": obj{"path": "SKILL.md"}, "error": "boom"}})
	fx.v1Part("ses_v1_scan", "v1-a1", "v1-p-edit", t0+25, obj{"type": "tool", "callID": "c-ed", "tool": "edit", "state": obj{"status": "completed", "input": obj{"path": "a.go"}, "output": "ok"}})
	fx.v1Part("ses_v1_scan", "v1-a1", "v1-p-patch", t0+26, obj{"type": "tool", "callID": "c-pa", "tool": "apply_patch", "state": obj{"status": "completed", "metadata": obj{"files": []obj{{"filePath": "b.go"}}}, "output": "ok"}})
	fx.v1Msg("ses_v1_scan", "v1-u-cmp", t0+30, userMsg(t0+30))
	fx.v1Part("ses_v1_scan", "v1-u-cmp", "v1-p-cmp", t0+30, obj{"type": "compaction", "auto": true})
	fx.v1Msg("ses_v1_scan", "v1-a-cmp", t0+40, obj{"role": "assistant", "parentID": "v1-u-cmp", "summary": true, "path": obj{"cwd": skillDir}, "time": obj{"created": t0 + 40, "completed": t0 + 50}, "tokens": obj{"input": 10, "output": 5}})

	fx.v2Session("ses_v2_scan", "", skillDir, "Real V2 Title", t0, nil)
	fx.v2Msg("ses_v2_scan", "v2-sys", "system", 1, t0+1, obj{"text": "system prompt"})
	fx.v2Msg("ses_v2_scan", "v2-u1", "user", 2, t0+10, obj{"text": "<skill><name>v2-prompt-skill</name></skill> hello"})
	fx.v2Msg("ses_v2_scan", "v2-a1", "assistant", 3, t0+20, obj{"model": obj{"id": "claude-opus-5-5"}, "finish": "stop", "time": obj{"created": t0 + 20, "completed": t0 + 30}})
	fx.v2Part("ses_v2_scan", "v2-a1", 0, "tool", "c1", t0+21, obj{"type": "tool", "id": "c1", "name": "read", "state": obj{"status": "completed", "input": obj{"filePath": "SKILL.md"}, "content": []obj{{"type": "text", "text": strings.Repeat("x", 4096)}}}})
	fx.v2Part("ses_v2_scan", "v2-a1", 1, "tool", "c2", t0+22, obj{"type": "tool", "id": "c2", "name": "write", "state": obj{"status": "completed", "input": obj{"filePath": "c.go"}, "output": "ok"}})
	fx.v2Part("ses_v2_scan", "v2-a1", 2, "tool", "c3", t0+23, obj{"type": "tool", "id": "c3", "name": "shell", "state": obj{"status": "error", "error": ruleRefusal + " shell"}})
	fx.v2Msg("ses_v2_scan", "v2-a-inline", "assistant", 4, t0+35, obj{
		"model": obj{"id": "claude-opus-5-5"}, "finish": "stop", "time": obj{"created": t0 + 35, "completed": t0 + 40},
		"content": []obj{
			{"type": "text", "text": "inline ok", "state": "ignored"},
			{"type": "tool", "id": "c4", "name": "skill", "state": obj{"status": "completed", "input": obj{"skill": "inline-skill"}, "output": "loaded"}},
			{"type": "tool", "id": "c5", "name": "bash", "state": obj{"status": 123}},
		},
	})
	fx.v2Msg("ses_v2_scan", "v2-cmp-ok", "compaction", 5, t0+50, obj{"status": "completed", "reason": "auto", "summary": "done", "time": obj{"created": t0 + 50, "completed": t0 + 55}})
	fx.v2Msg("ses_v2_scan", "v2-cmp-fail", "compaction", 6, t0+60, obj{"status": "failed", "reason": "manual", "time": obj{"created": t0 + 60, "completed": t0 + 65}})
	fx.v2Msg("ses_v2_scan", "v2-sw", "location-switched", 7, t0+70, obj{"location": obj{"directory": "/work/other"}, "previous": obj{"location": obj{"directory": skillDir}}})
	for i := range 140 {
		seq := int64(8 + 2*i)
		fx.v2Msg("ses_v2_scan", "v2-lu-"+strconv.Itoa(i), "user", seq, t0+100+int64(i)*10, obj{"text": "turn " + strconv.Itoa(i)})
		fx.v2Msg("ses_v2_scan", "v2-la-"+strconv.Itoa(i), "assistant", seq+1, t0+105+int64(i)*10, obj{"model": obj{"id": "m"}, "finish": "stop", "time": obj{"created": t0 + 105 + int64(i)*10, "completed": t0 + 108 + int64(i)*10}, "tokens": obj{"input": 10, "output": 5}})
	}
	fx.v1Session("ses_v2_legacy", "", skillDir, "Resumed Title", t0)
	fx.v1Msg("ses_v2_legacy", "leg-u1", t0+10, userMsg(t0+10))
	fx.v1Part("ses_v2_legacy", "leg-u1", "leg-pu1", t0+10, obj{"type": "text", "text": "legacy prompt"})
	fx.v1Msg("ses_v2_legacy", "leg-a1", t0+20, asstMsg("leg-u1", skillDir, t0+20, nil))
	fx.v1Part("ses_v2_legacy", "leg-a1", "leg-pt1", t0+21, obj{"type": "tool", "callID": "lc1", "tool": "read", "state": obj{"status": "completed", "input": obj{"path": "SKILL.md"}, "output": "ok"}})
	fx.v2Session("ses_v2_legacy", "", skillDir, "Resumed Title", t0, nil)
	fx.exec(`UPDATE session_v2 SET time_updated = ? WHERE id = 'ses_v2_legacy'`, t0+200)
	fx.v2Msg("ses_v2_legacy", "leg-u1", "user", 1, t0+10, obj{"text": "legacy prompt"})
	fx.v2Msg("ses_v2_legacy", "leg-a1", "assistant", 2, t0+20, obj{"model": obj{"id": "m"}, "finish": "stop", "time": obj{"created": t0 + 20, "completed": t0 + 25}})
	fx.v2Msg("ses_v2_legacy", "leg-u2", "user", 3, t0+100, obj{"text": "resumed prompt"})
	fx.v2Msg("ses_v2_legacy", "leg-a2", "assistant", 4, t0+110, obj{"model": obj{"id": "m"}, "finish": "stop", "time": obj{"created": t0 + 110, "completed": t0 + 120}, "tokens": obj{"input": 5, "output": 5}})
	fx.v1Session("ses_v2_sys_otherdir", "", "/work/orig", "Suppressed Title", t0)
	fx.v1Msg("ses_v2_sys_otherdir", "so-u1", t0+10, userMsg(t0+10))
	fx.v1Part("ses_v2_sys_otherdir", "so-u1", "so-pu1", t0+10, obj{"type": "text", "text": "hello"})
	fx.v2Session("ses_v2_sys_otherdir", "", "/work/other", "Suppressed Title", t0, nil)
	fx.exec(`UPDATE session_v2 SET time_updated = ? WHERE id = 'ses_v2_sys_otherdir'`, t0+200)
	fx.v2Msg("ses_v2_sys_otherdir", "so-u1", "user", 1, t0+10, obj{"text": "hello"})
	fx.v2Msg("ses_v2_sys_otherdir", "so-sys", "system", 2, t0+100, obj{"text": "resumed system prompt"})
	fx.exec("COMMIT")
	fx.close()

	wantTotals := map[string]int{
		"ses_v1_scan":         13,
		"ses_v2_scan":         294,
		"ses_v2_legacy":       7,
		"ses_v2_sys_otherdir": 1,
	}
	for _, sid := range []string{"ses_v1_scan", "ses_v2_scan", "ses_v2_legacy", "ses_v2_sys_otherdir"} {
		full := readOpenCodeShapes(t, path, sid, agents.HistoryReadOptions{IncludeSupplemental: true})
		scan := readOpenCodeShapes(t, path, sid, agents.HistoryReadOptions{IncludeSupplemental: false, ScanOnly: true})
		scanWithSupp := readOpenCodeShapes(t, path, sid, agents.HistoryReadOptions{IncludeSupplemental: true, ScanOnly: true})
		if len(full) == 0 {
			t.Fatalf("%s: expected non-empty segments", sid)
		}
		if !slices.Equal(scan, full) {
			t.Fatalf("%s: ScanOnly(IncludeSupplemental=false) = %+v, want %+v", sid, scan, full)
		}
		if !slices.Equal(scanWithSupp, full) {
			t.Fatalf("%s: ScanOnly(IncludeSupplemental=true) = %+v, want %+v", sid, scanWithSupp, full)
		}
		total := 0
		for _, s := range full {
			total += s.RecordCount
		}
		if total != wantTotals[sid] {
			t.Fatalf("%s: total records = %d, want %d (segs=%+v)", sid, total, wantTotals[sid], full)
		}
	}
}

func TestOpenCodeToolOutcomeSingleDecodeMatches(t *testing.T) {
	t.Parallel()
	st := toolState{
		Status:  "completed",
		Content: json.RawMessage(`[{"type":"text","text":"line1"},{"type":"image","text":"ignored"},{"type":"text","text":"line2"}]`),
		Output:  json.RawMessage(`"fallback"`),
	}
	status, denial, out := toolOutcome(st)
	if status != "completed" || denial != "" || out != "line1\nline2" {
		t.Fatalf("got (%q,%q,%q), want (completed, , line1\\nline2)", status, denial, out)
	}
	st2 := toolState{Status: "completed", Output: json.RawMessage(`"plain out"`)}
	status, denial, out = toolOutcome(st2)
	if status != "completed" || denial != "" || out != "plain out" {
		t.Fatalf("got (%q,%q,%q), want (completed, , plain out)", status, denial, out)
	}
}

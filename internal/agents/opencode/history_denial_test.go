//go:build !windows

package opencode

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestOpenCode244PermissionRejectionsReadLikeTheLivePlugin(t *testing.T) {
	for _, tc := range []struct {
		name, errJSON, status, denial string
	}{
		{"rule", `{"type":"permission.rejected","message":"Permission denied: shell"}`, "denied", "rule"},
		{"non-interactive ask", `{"type":"permission.rejected","message":"This non-interactive run cannot ask the user for permission, so the request was rejected. Continue without this action."}`, "denied", "ask"},
		{"reject with feedback", `{"type":"permission.rejected","message":"Do not run that shell command"}`, "denied", "ask"},
		{"plain reject", `{"type":"aborted","message":"The user declined this tool call"}`, "denied", "ask"},
		{"rejected without a message", `{"type":"permission.rejected","message":""}`, "denied", "rule"},
		{"step interrupted", `{"type":"aborted","message":"Step interrupted"}`, "error", ""},
		{"location shut down", `{"type":"aborted","message":"Interaction cancelled because the location shut down"}`, "error", ""},
		{"tool failure", `{"type":"tool.execution","message":"exit 1"}`, "error", ""},
	} {
		st := toolState{Status: "error", Error: json.RawMessage(tc.errJSON)}
		status, denial, _ := toolOutcome(st)
		if status != tc.status || denial != tc.denial {
			t.Errorf("%s: %s/%s, want %s/%s", tc.name, status, denial, tc.status, tc.denial)
		}
	}
}

func TestOpenCode244PlainRejectionUploadsAsAnAskDenial(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV2a, ddlV2bExtra, `ALTER TABLE session_v2 ADD time_suspended integer`)
	errs := map[string]string{
		"call_rule":  `{"type":"permission.rejected","message":"Permission denied: shell"}`,
		"call_feed":  `{"type":"permission.rejected","message":"Do not run that shell command"}`,
		"call_plain": `{"type":"aborted","message":"The user declined this tool call"}`,
		"call_stop":  `{"type":"aborted","message":"Step interrupted"}`,
	}
	f.v2Session("ses_deny", "", repo, "Denials", t0, nil)
	f.v2Msg("ses_deny", "msg_u", "user", 1, t0+10, obj{"text": "echo ASK-DENY"})
	f.v2Msg("ses_deny", "msg_a", "assistant", 2, t0+20, obj{"model": obj{"id": "m"}, "finish": "error", "error": obj{"type": "aborted", "message": "Step interrupted"}, "time": obj{"created": t0 + 20, "completed": t0 + 30}})
	i := 0
	for call, e := range errs {
		var raw obj
		if err := json.Unmarshal([]byte(e), &raw); err != nil {
			t.Fatal(err)
		}
		f.v2Part("ses_deny", "msg_a", i, "tool", call, t0+21, obj{"type": "tool", "id": call, "name": "shell", "state": obj{"status": "error", "input": obj{"command": "echo ASK-DENY"}, "error": raw}})
		i++
	}
	f.close()
	c := mustRead(t, f.path, "ses_deny", nil)
	want := map[string][2]string{"call_rule": {"denied", "rule"}, "call_feed": {"denied", "ask"}, "call_plain": {"denied", "ask"}, "call_stop": {"error", ""}}
	for call, w := range want {
		s := c.toolSpan("msg_a:" + call)
		if s == nil || attrStr(s.Attributes, "opencode.tool.status") != w[0] || attrStr(s.Attributes, "opencode.tool.denial") != w[1] {
			t.Errorf("%s: span %v", call, s)
		}
	}
}

func TestOpenCode244SuspendedSessionIsNotBusy(t *testing.T) {
	dataDir := isolate(t)
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV2a, ddlV2bExtra, `ALTER TABLE session_v2 ADD time_suspended integer`)
	busyAt := time.Now().Add(-2 * time.Hour).UnixMilli()
	for id, suspended := range map[string]any{"ses_plain_reject": busyAt, "ses_still_running": busyAt - 1000, "ses_never_suspended": nil} {
		f.v2Session(id, "", t.TempDir(), id, busyAt-60_000, obj{"time_busy": busyAt, "time_suspended": suspended, "time_updated": busyAt})
		f.v2Msg(id, id+"-u", "user", 1, busyAt-50_000, obj{"text": "go"})
	}
	f.close()
	files := discover(t, time.Now(), time.Hour)
	byID := map[string]agents.HistoryFile{}
	for _, hf := range files {
		byID[hf.SessionID] = hf
	}
	for id, active := range map[string]bool{"ses_plain_reject": false, "ses_still_running": true, "ses_never_suspended": true} {
		if byID[id].Active != active {
			t.Errorf("%s: active %v, want %v", id, byID[id].Active, active)
		}
		snap, err := Agent{}.StatHistorySession(context.Background(), byID[id], nil)
		if err != nil || snap.Busy != active {
			t.Errorf("%s: busy %v (%v), want %v", id, snap.Busy, err, active)
		}
	}
}

package cursor

import (
	"encoding/json"
	"testing"
)

func TestCoachCallKeepsCursorErrorMessage(t *testing.T) {
	var in cursorHookInput
	if err := json.Unmarshal([]byte(`{"tool_name":"Shell","tool_use_id":"c1","tool_input":{"command":"go test"},"failure_type":"error","error_message":"exit status 1"}`), &in); err != nil {
		t.Fatal(err)
	}
	if c := coachCall(&in, true, ""); !c.Failed || c.Error != "exit status 1" {
		t.Fatalf("call = %+v", c)
	}
}

package copilot

import (
	"encoding/json"
	"testing"
)

func TestCoachCallKeepsCopilotFailureText(t *testing.T) {
	var in hookInput
	if err := json.Unmarshal([]byte(`{"tool_name":"Edit","tool_input":{"path":"/r/a.go","old_str":"a","new_str":"b"},"tool_result":{"result_type":"failure","text_result_for_llm":"no match"}}`), &in); err != nil {
		t.Fatal(err)
	}
	if c := coachCall(&in, "PostToolUse", ""); !c.Failed || c.Error != "no match" {
		t.Fatalf("call = %+v", c)
	}
}

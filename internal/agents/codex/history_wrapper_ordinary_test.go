package codex

import "testing"

func TestHistoryCodexWrapperKeepsOrdinaryEvents(t *testing.T) {
	a := initCodexOriginRepo(t, "alpha", "https://github.com/fruit/alpha.git")
	lines := []string{
		`{"type":"session_meta","payload":{"cwd":` + jsonText(a) + `}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"outer","name":"exec","input":"script"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":19},"last_token_usage":{"input_tokens":15,"output_tokens":4,"total_tokens":19}}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Reasoning","id":"think","summary_text":["plan"]}}}`,
		`{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"plan"}]}}`,
		shortCommand("inner", "A_TEXT"),
		`{"type":"token_usage_record","payload":{"usage":{"input_tokens":15,"output_tokens":4,"total_tokens":19}}}`,
		`{"type":"world_state","payload":{"state":{"environments":{"environments":{"local":{"cwd":` + jsonText(a) + `}}}}}}`,
		`{"type":"event_msg","payload":{"type":"item_started","item":{"type":"CommandExecution","id":"inner","cwd":` + jsonText(fileURL(a)) + `,"status":"inProgress"}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","id":"say","content":[{"type":"Text","text":"ok"}]}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"local","server":"orchard","tool":"plume","arguments":{},"status":"completed","result":{"content":[{"type":"text","text":"A_TEXT"}]}}}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"outer","output":"done"}}`,
	}
	got := codexLiveResults(t, lines...)
	for _, id := range []string{"inner", "local", "outer"} {
		if got[id] == nil {
			t.Errorf("ordinary wrapper lost %s", id)
		}
	}
}

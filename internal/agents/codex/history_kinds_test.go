package codex

import (
	"fmt"
	"path/filepath"
	"testing"
)

var codex0178ItemKinds = []string{
	"UserMessage", "FunctionCallOutput", "HookPrompt", "AgentMessage", "Plan", "Reasoning", "CommandExecution",
	"DynamicToolCall", "CollabAgentToolCall", "SubAgentActivity", "WebSearch", "ImageView", "Extension",
	"ImageGeneration", "EnteredReviewMode", "ExitedReviewMode", "FileChange", "McpToolCall", "ContextCompaction",
}

func TestHistoryCodexWrapperItemKinds(t *testing.T) {
	if len(codexItemKinds) != len(codex0178ItemKinds) {
		t.Fatalf("parser knows %d item kinds, Codex 0.178.0 has %d: review placement before adding a kind", len(codexItemKinds), len(codex0178ItemKinds))
	}
	a := initCodexOriginRepo(t, "alpha", "https://github.com/fruit/alpha.git")
	b := initCodexOriginRepo(t, "beta", "https://github.com/fruit/beta.git")
	meta := `{"type":"session_meta","payload":{"cwd":` + jsonText(a) + `}}`
	const start = `{"type":"response_item","payload":{"type":"custom_tool_call","call_id":"outer","name":"exec","input":"script"}}`
	const end = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"outer","output":"done"}}`
	for _, kind := range append(codex0178ItemKinds, "FutureTool") {
		t.Run(kind, func(t *testing.T) {
			if kind != "FutureTool" && !codexItemKinds[kind] {
				t.Fatalf("%s is missing from the parser's item kinds", kind)
			}
			item := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":%q,"id":"k","path":%s}}}`, kind, jsonText(fileURL(filepath.Join(b, "seed.png"))))
			got := codexLiveResults(t, meta, start, item, shortCommand("inner", "A_TEXT"), end)
			kept := got["inner"] != nil && got["outer"] != nil
			if kept == (kind == "FutureTool") {
				t.Errorf("%s: inner and wrapper kept = %v", kind, kept)
			}
		})
	}
}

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

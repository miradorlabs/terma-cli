package grok

func (Agent) HistoryLogWitness(event string) bool {
	switch event {
	case "grok_code.api_request", "grok_code.api_error", "grok_code.assistant_response", "grok_code.user_prompt", "grok_code.tool_result", "grok_code.tool_decision", "grok_code.compaction":
		return true
	}
	return false
}

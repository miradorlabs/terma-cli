package claude

func (Agent) HistoryLogWitness(event string) bool {
	switch event {
	case "claude_code.api_request", "claude_code.api_error", "claude_code.assistant_response", "claude_code.user_prompt", "claude_code.tool_result", "claude_code.tool_decision":
		return true
	}
	return false
}

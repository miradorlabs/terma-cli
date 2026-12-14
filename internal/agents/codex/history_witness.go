package codex

func (Agent) HistoryLogWitness(event string) bool {
	switch event {
	case "codex.user_prompt", "codex.sse_event", "codex.tool_result", "codex.tool_decision":
		return true
	}
	return false
}

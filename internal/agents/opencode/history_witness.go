package opencode

func (Agent) HistoryLogWitness(event string) bool {
	switch event {
	case "opencode.user_prompt":
		return true
	}
	return false
}

package pi

func (Agent) HistoryLogWitness(event string) bool {
	switch event {
	case "pi.user_prompt":
		return true
	}
	return false
}

package antigravity

func (Agent) HistoryEnvKeys() []string {
	return []string{"T3CODE_HOME"}
}

func (Agent) HistoryNeedsCwd() bool {
	return false
}

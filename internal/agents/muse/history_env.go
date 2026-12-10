package muse

func (Agent) HistoryEnvKeys() []string {
	return []string{"CODEX_HOME", "XDG_CONFIG_HOME"}
}

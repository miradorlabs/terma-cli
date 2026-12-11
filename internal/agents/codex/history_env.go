package codex

import "path/filepath"

func (Agent) HistoryEnvKeys() []string {
	return []string{"CODEX_HOME"}
}

func (Agent) HistoryNeedsCwd() bool {
	dir, err := codexHome()
	return err == nil && !filepath.IsAbs(dir)
}

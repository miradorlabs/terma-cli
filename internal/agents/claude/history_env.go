package claude

import "path/filepath"

func (Agent) HistoryEnvKeys() []string {
	return []string{"CLAUDE_CONFIG_DIR"}
}

func (Agent) HistoryNeedsCwd() bool {
	dir, err := claudeProjectsDir()
	return err == nil && !filepath.IsAbs(dir)
}

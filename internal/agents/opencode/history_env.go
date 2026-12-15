package opencode

import (
	"os"
	"path/filepath"
	"strings"
)

func (Agent) HistoryEnvKeys() []string {
	return []string{"OPENCODE_DB", "XDG_DATA_HOME"}
}

func (Agent) HistoryNeedsCwd() bool {
	db := strings.TrimSpace(os.Getenv("OPENCODE_DB"))
	data := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
	return db != ":memory:" && !filepath.IsAbs(db) && data != "" && !filepath.IsAbs(data)
}

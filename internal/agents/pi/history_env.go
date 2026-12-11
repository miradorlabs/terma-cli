package pi

import (
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
)

func (Agent) HistoryEnvKeys() []string {
	return []string{"PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR", "PI_CONFIG_DIR", "XDG_DATA_HOME"}
}

func (Agent) HistoryNeedsCwd() bool {
	return runtime.GOOS != "windows" && pisession.HistoryNeedsCwd()
}

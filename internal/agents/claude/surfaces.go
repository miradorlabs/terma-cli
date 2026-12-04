package claude

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (Agent) Present() bool {
	if _, err := exec.LookPath("claude"); err == nil {
		return true
	}
	return desktopInstalled()
}

var _ agents.Present = Agent{}

func (a Agent) Surfaces() []agents.Surface {
	return []agents.Surface{{
		Name: name, DisplayName: "Claude Code & Desktop",
		Installed: func(ctx context.Context) bool { return a.Installed(ctx) || desktopInstalled() },
	}}
}

func desktopInstalled() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	home, _ := os.UserHomeDir()
	for _, path := range []string{"/Applications/Claude.app", filepath.Join(home, "Applications", "Claude.app")} {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

package codex

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (Agent) Present() bool {
	if _, err := exec.LookPath("codex"); err == nil {
		return true
	}
	return desktopInstalled(context.Background())
}

var _ agents.Present = Agent{}

func (a Agent) Surfaces() []agents.Surface {
	return []agents.Surface{{
		Name: name, DisplayName: "Codex TUI & Desktop",
		Installed: func(ctx context.Context) bool { return a.Installed(ctx) || desktopInstalled(ctx) },
	}}
}

func desktopInstalled(context.Context) bool {
	return len(desktopApps()) > 0
}

func desktopApps() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	home, _ := os.UserHomeDir()
	var out []string
	for _, path := range []string{"/Applications/ChatGPT.app", filepath.Join(home, "Applications", "ChatGPT.app")} {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			out = append(out, path)
		}
	}
	return out
}

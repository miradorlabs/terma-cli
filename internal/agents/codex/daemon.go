package codex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

type daemon struct {
	PID     int
	Started time.Time
}

func runningDaemon() (daemon, bool) {
	home, err := codexHome()
	if err != nil {
		return daemon{}, false
	}
	data, err := os.ReadFile(filepath.Join(home, "app-server-daemon", "daemon.pid"))
	if err != nil || len(data) > 64<<10 {
		return daemon{}, false
	}
	var rec struct {
		PID      int `json:"pid"`
		Identity struct {
			StartSeconds int64 `json:"startSeconds"`
		} `json:"processIdentity"`
	}
	if json.Unmarshal(data, &rec) != nil || rec.PID <= 1 || rec.Identity.StartSeconds <= 0 {
		return daemon{}, false
	}
	if !procinfo.Alive(rec.PID) {
		return daemon{}, false
	}
	return daemon{PID: rec.PID, Started: time.Unix(rec.Identity.StartSeconds, 0)}, true
}

const desktopServerPath = "Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"

func runningDesktopServer() (daemon, bool) {
	ours, err := codexHome()
	if err != nil {
		return daemon{}, false
	}
	var oldest daemon
	for _, app := range desktopApps() {
		path, err := filepath.EvalSymlinks(filepath.Join(app, desktopServerPath))
		if err != nil {
			continue
		}
		for _, p := range procinfo.Running(path) {
			if filepath.Clean(processCodexHome(p.Env)) == filepath.Clean(ours) && (oldest.PID == 0 || p.Started.Before(oldest.Started)) {
				oldest = daemon{PID: p.PID, Started: p.Started}
			}
		}
	}
	return oldest, oldest.PID != 0
}

func processCodexHome(env []string) string {
	var home, codex string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "CODEX_HOME="); ok {
			codex = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(kv, "HOME="); ok {
			home = v
		}
	}
	if codex != "" {
		return codex
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".codex")
}

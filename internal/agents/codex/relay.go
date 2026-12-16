package codex

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/config"
)

const (
	configChangedFile = "codex-config-changed"
	daemonRestart     = "restart Codex's background server with `codex app-server daemon restart` (running work may be interrupted)"
	desktopReopen     = "quit and reopen the Codex desktop app"
)

func (a Agent) ConfigureRelay(_ context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	h := exporter{dir: a.ConfigDir}
	before := configBytes()
	result, err := relayexport.Native(h, cfg)
	if err != nil {
		return result, err
	}
	marker := a.configChangedPath()
	if _, err := os.Stat(marker); err != nil || !bytes.Equal(before, configBytes()) {
		if os.MkdirAll(filepath.Dir(marker), 0o700) == nil {
			_ = config.WriteFileAtomic(marker, []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), 0o600)
		}
	}
	_, daemon := a.daemonPredates()
	_, app := a.desktopPredates()
	switch {
	case daemon && app:
		result.Notes = append(result.Notes, "Restart Codex so it starts sending to Terma: quit and reopen the desktop app, and run `codex app-server daemon restart` (running work may be interrupted).")
	case daemon:
		result.Notes = append(result.Notes, "Restart Codex's background server so it starts sending to Terma: `codex app-server daemon restart` (running work may be interrupted).")
	case app:
		result.Notes = append(result.Notes, "Quit and reopen the Codex desktop app so it starts sending to Terma.")
	}
	return result, nil
}

func (a Agent) UnconfigureRelay(ctx context.Context, _ string) (agents.RelayResult, error) {
	result, err := relayexport.Unnative(exporter{dir: a.ConfigDir})
	if err != nil {
		return result, err
	}
	_ = os.Remove(a.configChangedPath())
	if len(result.Paths) == 0 {
		return result, nil
	}
	if _, running := runningDaemon(); running {
		result.Notes = append(result.Notes, "Restart Codex's background server so it stops sending to Terma: `codex app-server daemon restart` (running work may be interrupted).")
	}
	if desktopInstalled(ctx) {
		result.Notes = append(result.Notes, "Quit and reopen the Codex desktop app so it stops sending to Terma.")
	}
	return result, nil
}

func configBytes() []byte {
	path, err := exporter{}.ConfigPath()
	if err != nil {
		return nil
	}
	data, _ := os.ReadFile(path)
	return data
}

func (a Agent) RelayPointed(addr string) (bool, bool) {
	return relayexport.NativePointed(exporter{dir: a.ConfigDir}, addr), true
}

func (a Agent) RelayProblem(string) (string, string, bool) {
	if d, ok := a.daemonPredates(); ok {
		return fmt.Sprintf("Codex's background server (pid %d) started before Codex was pointed at the relay, and its threads still export where they did", d.PID), daemonRestart, true
	}
	if d, ok := a.desktopPredates(); ok {
		return fmt.Sprintf("the Codex desktop app's server (pid %d) started before Codex was pointed at the relay, so its threads' telemetry does not reach Terma and they show no client, tokens or cost", d.PID), desktopReopen, true
	}
	return "", "", false
}

func (a Agent) configChangedPath() string {
	return filepath.Join(a.ConfigDir, config.SetupDir, configChangedFile)
}

func (a Agent) daemonPredates() (daemon, bool) {
	return a.predates(runningDaemon)
}

func (a Agent) desktopPredates() (daemon, bool) {
	return a.predates(runningDesktopServer)
}

func (a Agent) predates(running func() (daemon, bool)) (daemon, bool) {
	d, ok := running()
	if !ok {
		return d, false
	}
	data, err := os.ReadFile(a.configChangedPath())
	if err != nil {
		return d, false
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
	return d, err == nil && d.Started.Before(at)
}

var (
	_ agents.RelayExporter = Agent{}
	_ agents.RelayChecker  = Agent{}
)

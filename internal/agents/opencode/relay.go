package opencode

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const (
	setupFix = "terma setup"

	restartNote = `Restart OpenCode to load terma's plugin. A long-running "opencode serve", the OpenCode 2 background service or T3 Code's OpenCode server needs a restart too.`

	refusedLine = "failed to load plugin"
	logTail     = 256 << 10
	maxReason   = 200
)

func (Agent) RelayRefusal(ctx context.Context) error {
	if why, old := tooOld(ctx); old {
		return errors.New(why)
	}
	return nil
}

func (a Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	if err := a.RelayRefusal(ctx); err != nil {
		return agents.RelayResult{}, err
	}
	h := exporter{dir: a.ConfigDir, hook: cfg.HookCommand}
	if err := h.Connect(harness.Exporter{Endpoint: cfg.Endpoint, APIKey: cfg.Token, Signals: harness.AllSignals}, true); err != nil {
		return agents.RelayResult{}, err
	}
	var result agents.RelayResult
	if path, err := h.ConfigPath(); err == nil {
		result.Paths = append(result.Paths, path)
	}
	result.Notes = append(result.Notes, restartNote)
	return result, nil
}

func (a Agent) UnconfigureRelay(context.Context, string) (agents.RelayResult, error) {
	return relayexport.Unnative(exporter{dir: a.ConfigDir})
}

func (a Agent) RelayPointed(addr string) (bool, bool) {
	if !(exporter{}).Detect(context.Background()).Found {
		return false, false
	}
	if !relayexport.NativePointed(exporter{dir: a.ConfigDir}, addr) {
		return false, true
	}
	_, _, problem := a.relayProblem(addr)
	return !problem, true
}

func (a Agent) RelayProblem(addr string) (detail, fix string, problem bool) {
	if !(exporter{}).Detect(context.Background()).Found {
		return "", "", false
	}
	if detail, fix, problem := a.relayProblem(addr); problem {
		return detail, fix, true
	}
	st, err := exporter{dir: a.ConfigDir}.Status()
	if err != nil {
		return "", "", false
	}
	if i := slices.IndexFunc(st.Conflicts, func(c harness.Conflict) bool { return c.Advisory }); i >= 0 {
		c := st.Conflicts[i]
		return displayName + ": " + c.Key + "=" + c.Value + " is " + c.Reason, "unset it", true
	}
	return "", "", false
}

func (a Agent) relayProblem(addr string) (detail, fix string, problem bool) {
	if why, old := tooOld(context.Background()); old {
		return why, "upgrade OpenCode, then run terma setup", true
	}
	h := exporter{dir: a.ConfigDir}
	path, err := h.ConfigPath()
	if err != nil {
		return "", "", false
	}
	return pluginProblem(h, path, addr, true)
}

func pluginProblem(h exporter, path, addr string, checkAddr bool) (detail, fix string, problem bool) {
	cfg, current := pluginCurrent(path)
	if !current || (checkAddr && !relayexport.NativePointed(h, addr)) {
		return "OpenCode's terma plugin " + output.TildePath(path) + " is missing, not this terma's or not pointed at the local relay, so no hook claims OpenCode's sessions and nothing of them is exported", setupFix, true
	}
	if terma := cfg.HookCommand[0]; !runnable(terma) {
		return "OpenCode's terma plugin runs " + output.TildePath(terma) + ", which is not there or cannot be run, so the plugin cannot run terma and OpenCode sessions are not recorded", setupFix, true
	}
	if reason, refused := pluginRefused(path); refused {
		return "OpenCode refused to load terma's plugin " + output.TildePath(path) + ": " + reason, "terma setup, then restart OpenCode", true
	}
	return "", "", false
}

func pluginCurrent(path string) (*opencodeConfig, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	cfg, ok := readPluginConfig(data)
	if !ok || len(cfg.HookCommand) == 0 {
		return nil, false
	}
	want, err := renderPlugin(*cfg)
	return cfg, err == nil && bytes.Equal(want, data)
}

func runnable(command string) bool {
	if !strings.ContainsAny(command, `/\`) {
		found, err := exec.LookPath(command)
		if err != nil {
			return false
		}
		command = found
	}
	return executable(command)
}

func (a Agent) RelayTokenCurrent(token string) (tokenMatches, known bool) {
	path, err := exporter{dir: a.ConfigDir}.ConfigPath()
	if err != nil {
		return false, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, false
	}
	cfg, ok := readPluginConfig(data)
	if !ok || cfg.HeadersHelper != "" {
		return false, false
	}
	bearer, ok := cfg.Headers[opencodeAuthorizationHeader]
	if !ok {
		return false, false
	}
	return bearer == "Bearer "+token, true
}

func opencodeLogDir() (string, error) {
	dir, err := opencodeDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "log"), nil
}

func opencodeDataDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); dir != "" {
		return filepath.Join(dir, "opencode"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "opencode"), nil
}

var (
	logStamp       = regexp.MustCompile(`\btimestamp=(\S+)`)
	logStampSecond = regexp.MustCompile(`^\S+ (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}) `)
)

func pluginRefused(path string) (string, bool) {
	written, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	dir, err := opencodeLogDir()
	if err != nil {
		return "", false
	}
	tail, ok := newestLogTail(dir)
	if !ok {
		return "", false
	}
	reason, refused := "", false
	for line := range strings.Lines(tail) {
		line = strings.TrimRight(line, "\r\n")
		if !strings.Contains(line, refusedLine) || !strings.Contains(line, opencodePluginFile) {
			continue
		}
		if at, precision, ok := logLineTime(line); ok && at.Before(written.ModTime().Truncate(precision)) {
			continue
		}
		reason, refused = refusalReason(line), true
	}
	return reason, refused
}

func newestLogTail(dir string) (string, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}
	var newest string
	var at time.Time
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if newest == "" || info.ModTime().After(at) {
			newest, at = e.Name(), info.ModTime()
		}
	}
	if newest == "" {
		return "", false
	}
	f, err := os.Open(filepath.Join(dir, newest))
	if err != nil {
		return "", false
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > logTail {
		if _, err := f.Seek(-logTail, io.SeekEnd); err != nil {
			return "", false
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, logTail))
	if err != nil {
		return "", false
	}
	return string(data), true
}

func logLineTime(line string) (time.Time, time.Duration, bool) {
	if m := logStamp.FindStringSubmatch(line); m != nil {
		if at, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
			return at, time.Millisecond, true
		}
	}
	if m := logStampSecond.FindStringSubmatch(line); m != nil {
		if at, err := time.ParseInLocation("2006-01-02T15:04:05", m[1], time.UTC); err == nil {
			return at, time.Second, true
		}
	}
	return time.Time{}, 0, false
}

func refusalReason(line string) string {
	reason := line
	for _, field := range []string{`cause="`, `error="`} {
		if _, after, ok := strings.Cut(line, field); ok {
			reason = quoted(after)
			break
		}
	}
	if reason == line {
		if _, after, ok := strings.Cut(line, "error="); ok {
			reason = strings.TrimSpace(strings.TrimSuffix(after, refusedLine))
		}
	}
	if r := []rune(reason); len(r) > maxReason {
		reason = string(r[:maxReason]) + "…"
	}
	return reason
}

func quoted(s string) string {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return s[:i]
		}
	}
	return s
}

func (a Agent) HookPluginInstalled() bool {
	h := exporter{dir: a.ConfigDir}
	path, err := h.ConfigPath()
	if err != nil {
		return false
	}
	_, _, problem := pluginProblem(h, path, "", false)
	return !problem
}

var (
	_ agents.HookPlugin        = Agent{}
	_ agents.RelayExporter     = Agent{}
	_ agents.RelayRefuser      = Agent{}
	_ agents.RelayChecker      = Agent{}
	_ agents.RelayTokenChecker = Agent{}
)

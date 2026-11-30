package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

var antigravityVersionDir = hookrun.AgentStateDir(Agent{}.Name(), "versions")

const (
	antigravityVersionDepth  = 4
	antigravityVersionLimit  = 2 * time.Second
	antigravityVersionRetry  = time.Hour
	antigravityVersionOutput = 4 << 10
)

var antigravityBinaryNames = map[string]bool{"agy": true, "antigravity": true}

var (
	versionAncestors  = procinfo.Ancestors
	versionExecutable = procinfo.ExecutableOf
	askVersion        = askBinaryVersion
)

type antigravityVersionEntry struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"`
	Version string `json:"version"`
}

func lazyAntigravityVersion(ctx context.Context, env hookrun.Env) func() string {
	return sync.OnceValue(func() string { return antigravityVersion(ctx, env.StateDir) })
}

func withAgentVersion(a map[string]any, version func() string) map[string]any {
	if version != nil {
		if v := version(); v != "" {
			a[semconv.TermaMainAgentVersionKey] = v
		}
	}
	return a
}

func antigravityVersion(ctx context.Context, stateDir string) string {
	exe, ok := runningAntigravity()
	if !ok {
		return ""
	}
	info, err := os.Stat(exe.Run)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	entry := antigravityVersionEntry{Path: exe.Path, Size: info.Size(), ModTime: info.ModTime().UnixNano()}
	path := ""
	if stateDir != "" {
		key := fmt.Sprintf("%s|%d|%d", entry.Path, entry.Size, entry.ModTime)
		path = filepath.Join(stateDir, antigravityVersionDir, hookrun.EvidenceID(key)+".json")
	}
	if kept, ok := readAntigravityVersion(path); ok && kept.Path == entry.Path && kept.Size == entry.Size && kept.ModTime == entry.ModTime {
		return kept.Version
	}
	out, asked := askVersion(ctx, exe)
	if !asked {
		return ""
	}
	entry.Version = agyVersionRE.FindString(out)
	writeAntigravityVersion(path, entry)
	return entry.Version
}

func runningAntigravity() (procinfo.Executable, bool) {
	ancestors := versionAncestors()
	if len(ancestors) > antigravityVersionDepth {
		ancestors = ancestors[:antigravityVersionDepth]
	}
	for _, pid := range ancestors {
		if exe, ok := versionExecutable(pid); ok && antigravityBinaryNames[filepath.Base(exe.Path)] {
			return exe, true
		}
	}
	return procinfo.Executable{}, false
}

func readAntigravityVersion(path string) (antigravityVersionEntry, bool) {
	var e antigravityVersionEntry
	if path == "" {
		return e, false
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &e) != nil || agyVersionRE.FindString(e.Version) != e.Version {
		return antigravityVersionEntry{}, false
	}
	if e.Version == "" {
		if info, err := os.Stat(path); err != nil || time.Since(info.ModTime()) > antigravityVersionRetry {
			return antigravityVersionEntry{}, false
		}
	}
	return e, true
}

func writeAntigravityVersion(path string, e antigravityVersionEntry) {
	if path == "" {
		return
	}
	b, err := json.Marshal(e)
	if err != nil || os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	_ = hookrun.WriteState(path, b)
}

func askBinaryVersion(parent context.Context, exe procinfo.Executable) (string, bool) {
	ctx, cancel := context.WithTimeout(parent, antigravityVersionLimit)
	defer cancel()
	var out cappedBuffer
	cmd := exec.CommandContext(ctx, exe.Run, "--version")
	cmd.Args[0] = exe.Path
	cmd.Stdout = &out
	cmd.WaitDelay = 100 * time.Millisecond
	if err := cmd.Start(); err != nil {
		return "", false
	}
	_ = cmd.Wait()
	if parent.Err() != nil {
		return "", false
	}
	return out.String(), true
}

type cappedBuffer struct{ bytes.Buffer }

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := antigravityVersionOutput - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

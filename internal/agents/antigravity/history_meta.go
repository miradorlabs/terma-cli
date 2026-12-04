package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	antigravityMetaMaxBytes    = 64 << 10
	antigravityMetaParentDepth = 8
)

type cachedTranscriptChildren struct {
	size     int64
	modTime  time.Time
	children []string
}

var antigravitySubagentCache = struct {
	sync.Mutex
	byPath map[string]cachedTranscriptChildren
}{byPath: map[string]cachedTranscriptChildren{}}

func readAntigravityMetaCwd(appData, sessionID string) (string, bool) {
	if !session.ValidID(sessionID) {
		return "", false
	}
	conversations := filepath.Join(appData, "conversations")
	dirInfo, err := os.Lstat(conversations)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	f, err := os.OpenFile(filepath.Join(conversations, sessionID+".meta"), os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	b, err := io.ReadAll(io.LimitReader(f, antigravityMetaMaxBytes+1))
	if err != nil || len(b) > antigravityMetaMaxBytes {
		return "", false
	}
	var meta struct {
		Cwd string `json:"cwd"`
	}
	if json.Unmarshal(b, &meta) != nil {
		return "", false
	}
	if meta.Cwd == "" || !filepath.IsAbs(meta.Cwd) || slices.Contains(strings.Split(filepath.ToSlash(meta.Cwd), "/"), "..") {
		return "", false
	}
	return filepath.Clean(meta.Cwd), true
}

func resolveAntigravityMetaWorkspace(ctx context.Context, appData, sessionID string) (antigravityPlace, string, bool) {
	if cwd, ok := readAntigravityMetaCwd(appData, sessionID); ok {
		return antigravityPlace{cwd: cwd}, "", true
	}
	parents := antigravityMetaParents(ctx, appData)
	direct := parents[sessionID]
	if direct == "" {
		return antigravityPlace{}, "", false
	}
	seen := map[string]bool{sessionID: true}
	cur := direct
	for range antigravityMetaParentDepth {
		if cur == "" || seen[cur] {
			break
		}
		seen[cur] = true
		if cwd, ok := readAntigravityMetaCwd(appData, cur); ok {
			return antigravityPlace{cwd: cwd}, direct, true
		}
		cur = parents[cur]
	}
	return antigravityPlace{}, direct, false
}

func antigravityMetaParents(ctx context.Context, appData string) map[string]string {
	brain := filepath.Join(appData, "brain")
	entries, err := os.ReadDir(brain)
	if err != nil {
		return nil
	}
	parents := map[string]string{}
	for _, ent := range entries {
		if ctx.Err() != nil {
			break
		}
		id := ent.Name()
		if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 || !session.ValidID(id) {
			continue
		}
		transcript, unreadable, ok := antigravityHistoryTranscript(filepath.Join(brain, id))
		if !ok || unreadable != "" {
			continue
		}
		for _, child := range antigravityTranscriptChildren(transcript) {
			if child != id && session.ValidID(child) {
				if _, exists := parents[child]; !exists {
					parents[child] = id
				}
			}
		}
	}
	return parents
}

func antigravityTranscriptChildren(path string) []string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	size, modTime := info.Size(), info.ModTime()
	antigravitySubagentCache.Lock()
	hit, ok := antigravitySubagentCache.byPath[path]
	antigravitySubagentCache.Unlock()
	if ok && hit.size == size && hit.modTime.Equal(modTime) {
		return hit.children
	}
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() {
		return nil
	}
	var children []string
	seen := map[string]bool{}
	pendingInvoke := false
	br := bufio.NewReader(f)
	for {
		line, _, err := antigravityLine(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return children
		}
		if line == nil {
			pendingInvoke = false
			continue
		}
		hasPlanner := bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`))
		hasSubagent := bytes.Contains(line, []byte(`"INVOKE_SUBAGENT"`))
		hasGeneric := pendingInvoke && bytes.Contains(line, []byte(`"GENERIC"`)) && bytes.Contains(line, []byte("Created the following subagent"))
		if !hasPlanner && !hasSubagent && !hasGeneric {
			continue
		}
		var s struct {
			Type      string                `json:"type"`
			Content   string                `json:"content"`
			ToolCalls []antigravityToolCall `json:"tool_calls"`
		}
		if json.Unmarshal(line, &s) != nil {
			continue
		}
		switch s.Type {
		case "PLANNER_RESPONSE":
			pendingInvoke = false
			for _, tc := range s.ToolCalls {
				if tc.Name == "invoke_subagent" {
					pendingInvoke = true
					break
				}
			}
		case "INVOKE_SUBAGENT":
			for _, child := range antigravitySubagents(s.Content) {
				if !seen[child] {
					seen[child] = true
					children = append(children, child)
				}
			}
		case "GENERIC":
			if pendingInvoke {
				for _, child := range antigravitySubagents(s.Content) {
					if !seen[child] {
						seen[child] = true
						children = append(children, child)
					}
				}
			}
		}
	}
	antigravitySubagentCache.Lock()
	antigravitySubagentCache.byPath[path] = cachedTranscriptChildren{size: finfo.Size(), modTime: finfo.ModTime(), children: children}
	antigravitySubagentCache.Unlock()
	return children
}

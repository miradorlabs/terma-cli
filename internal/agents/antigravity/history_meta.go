package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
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

func validMetaPath(p string) bool {
	return p != "" && filepath.IsAbs(p) && !slices.Contains(strings.Split(filepath.ToSlash(p), "/"), "..")
}

func isT3AttachmentsDir(appData, dir string) bool {
	appData = filepath.Clean(appData)
	providers := filepath.Dir(filepath.Dir(filepath.Dir(appData)))
	userdata := filepath.Dir(providers)
	if filepath.Base(providers) != "providers" || filepath.Base(userdata) != "userdata" {
		return false
	}
	if dir != filepath.Join(userdata, "attachments") {
		return false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	resolved, ok := gitx.ResolveFolderFS(dir)
	if !ok {
		return false
	}
	_, _, place := gitx.PlaceFolderFS(resolved)
	return place == gitx.NoCheckout
}

func metaFolderCheckout(folder string) (string, string, string, bool) {
	info, err := os.Stat(folder)
	if err != nil || !info.IsDir() {
		return "", "", "", false
	}
	dir, ok := gitx.ResolveFolderFS(folder)
	if !ok {
		return "", "", "", false
	}
	_, gitDir, place := gitx.PlaceFolderFS(dir)
	if place != gitx.InCheckout {
		return "", "", "", false
	}
	commonDir := filepath.Clean(gitx.CommonDirFS(gitDir))
	if resolved, err := filepath.EvalSymlinks(commonDir); err == nil {
		commonDir = filepath.Clean(resolved)
	}
	originID, originURL := gitx.OriginFS(gitDir)
	return commonDir, originID, originURL, true
}

func antigravityHistoryCwds(appData, id, cwd string, workspaces []antigravityWorkspace) []string {
	var cwds []string
	add := func(c string) {
		if c != "" {
			c = filepath.Clean(c)
		}
		if !slices.Contains(cwds, c) {
			cwds = append(cwds, c)
		}
	}
	add(cwd)
	for _, w := range workspaces {
		add(w.folder)
	}
	meta, hasMeta, ok := readAntigravityMetaCwd(appData, id)
	switch {
	case hasMeta && ok:
		add(meta)
	case hasMeta || antigravityConversationsHidden(appData):
		add("")
	}
	return cwds
}

func antigravityConversationsHidden(appData string) bool {
	info, err := os.Lstat(filepath.Join(appData, "conversations"))
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	return !info.IsDir()
}

func readAntigravityMetaCwd(appData, sessionID string) (string, bool, bool) {
	if !session.ValidID(sessionID) {
		return "", false, false
	}
	conversations := filepath.Join(appData, "conversations")
	dirInfo, err := os.Lstat(conversations)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return "", false, false
	}
	f, err := os.OpenFile(filepath.Join(conversations, sessionID+".meta"), os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, false
		}
		return "", true, false
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", true, false
	}
	b, err := io.ReadAll(io.LimitReader(f, antigravityMetaMaxBytes+1))
	if err != nil || len(b) > antigravityMetaMaxBytes {
		return "", true, false
	}
	var meta struct {
		Cwd                   string   `json:"cwd"`
		AdditionalDirectories []string `json:"additional_directories"`
	}
	if json.Unmarshal(b, &meta) != nil || !validMetaPath(meta.Cwd) {
		return "", true, false
	}
	cwd := filepath.Clean(meta.Cwd)
	var others []string
	for _, raw := range meta.AdditionalDirectories {
		if !validMetaPath(raw) {
			return "", true, false
		}
		dir := filepath.Clean(raw)
		if dir == cwd || isT3AttachmentsDir(appData, dir) {
			continue
		}
		if !slices.Contains(others, dir) {
			others = append(others, dir)
		}
	}
	if len(others) > 0 {
		cwdCommon, cwdOriginID, cwdOriginURL, ok := metaFolderCheckout(cwd)
		if !ok {
			return "", true, false
		}
		for _, dir := range others {
			dirCommon, _, dirOriginURL, ok := metaFolderCheckout(dir)
			if !ok {
				return "", true, false
			}
			same := dirCommon == cwdCommon || (config.Owner(cwdOriginID) != "" && cwdOriginURL != "" && strings.EqualFold(cwdOriginURL, dirOriginURL))
			if !same {
				return "", true, false
			}
		}
	}
	return cwd, true, true
}

func resolveAntigravityMetaWorkspace(ctx context.Context, appData, sessionID string) (antigravityPlace, string, bool) {
	if cwd, hasMeta, ok := readAntigravityMetaCwd(appData, sessionID); hasMeta {
		if !ok {
			return antigravityPlace{}, "", false
		}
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
		if cwd, hasMeta, ok := readAntigravityMetaCwd(appData, cur); hasMeta {
			if !ok {
				return antigravityPlace{}, direct, false
			}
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
	ambiguous := map[string]bool{}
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
			if child == id || !session.ValidID(child) {
				continue
			}
			if prev, exists := parents[child]; exists && prev != id {
				ambiguous[child] = true
				continue
			}
			parents[child] = id
		}
	}
	for child := range ambiguous {
		delete(parents, child)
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
	invokeSteps := map[int64]bool{}
	deferred := map[int64]string{}
	add := func(content string) {
		for _, child := range antigravitySubagents(content) {
			if !seen[child] {
				seen[child] = true
				children = append(children, child)
			}
		}
	}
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
			continue
		}
		hasPlanner := bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`))
		hasSubagent := bytes.Contains(line, []byte(`"INVOKE_SUBAGENT"`))
		hasGeneric := bytes.Contains(line, []byte(`"GENERIC"`)) && bytes.Contains(line, []byte("conversationId"))
		if !hasPlanner && !hasSubagent && !hasGeneric {
			continue
		}
		var s struct {
			StepIndex *int64                `json:"step_index"`
			Type      string                `json:"type"`
			Content   string                `json:"content"`
			ToolCalls []antigravityToolCall `json:"tool_calls"`
		}
		if json.Unmarshal(line, &s) != nil {
			continue
		}
		switch s.Type {
		case "PLANNER_RESPONSE":
			if s.StepIndex == nil || *s.StepIndex < 0 {
				continue
			}
			for i, tc := range s.ToolCalls {
				if tc.Name != "invoke_subagent" {
					continue
				}
				stepIdx := *s.StepIndex + int64(i) + 1
				if content, ok := deferred[stepIdx]; ok {
					delete(deferred, stepIdx)
					add(content)
				} else {
					invokeSteps[stepIdx] = true
				}
			}
		case "INVOKE_SUBAGENT":
			if s.StepIndex != nil {
				delete(invokeSteps, *s.StepIndex)
			}
			add(s.Content)
		case "GENERIC":
			if s.StepIndex == nil || *s.StepIndex < 0 {
				continue
			}
			if invokeSteps[*s.StepIndex] {
				delete(invokeSteps, *s.StepIndex)
				add(s.Content)
			} else if len(antigravitySubagents(s.Content)) > 0 {
				deferred[*s.StepIndex] = s.Content
			}
		}
	}
	antigravitySubagentCache.Lock()
	antigravitySubagentCache.byPath[path] = cachedTranscriptChildren{size: finfo.Size(), modTime: finfo.ModTime(), children: children}
	antigravitySubagentCache.Unlock()
	return children
}

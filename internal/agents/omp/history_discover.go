package omp

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func sameParentSessionPath(subPath, parentPath, headerParent string, windows bool) bool {
	if strings.TrimSpace(headerParent) == "" || parentPath == "" {
		return false
	}
	norm := func(p string) string {
		if windows {
			p = strings.ReplaceAll(p, `\`, "/")
		}
		p = filepath.ToSlash(filepath.Clean(p))
		if windows {
			p = strings.ToLower(p)
		}
		return p
	}
	expected := norm(parentPath)
	if norm(headerParent) == expected {
		return true
	}
	if !windows {
		subDirReal, err1 := filepath.EvalSymlinks(filepath.Dir(subPath))
		hdrDirReal, err2 := filepath.EvalSymlinks(filepath.Dir(headerParent))
		if err1 == nil && err2 == nil && norm(subDirReal+".jsonl") == norm(filepath.Join(hdrDirReal, filepath.Base(headerParent))) {
			return true
		}
	}
	if tail := ompSessionTail(parentPath, windows); tail != "" && strings.HasSuffix(norm(headerParent), "/"+norm(tail)) {
		return true
	}
	return false
}

func ompSessionTail(parentPath string, windows bool) string {
	p := parentPath
	if windows {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(p)), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		name := parts[i]
		if i < len(parts)-1 {
			name += ".jsonl"
		}
		if ompFilenameRe.MatchString(name) {
			return strings.Join(parts[i:], "/")
		}
	}
	return ""
}

func matchesParentSession(subPath, parentPath, parentID, headerParent string, windows bool) bool {
	if sameParentSessionPath(subPath, parentPath, headerParent, windows) {
		return true
	}
	return parentID != "" && strings.TrimSpace(headerParent) == parentID
}

func ompParentSessionID(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if id := ompSessionIDFromFilename(filepath.Base(strings.ReplaceAll(ref, `\`, "/"))); id != "" {
		return id
	}
	if session.ValidID(ref) {
		return ref
	}
	if filepath.IsAbs(ref) {
		if fi, err := os.Lstat(ref); err == nil && fi.Mode().IsRegular() {
			if hdr, err := peekOmpSessionHeader(ref); err == nil && hdr.Type == "session" && session.ValidID(hdr.ID) {
				return hdr.ID
			}
		}
	}
	sum := sha256.Sum256([]byte(ref))
	return "missing-parent-" + hex.EncodeToString(sum[:8])
}

func sortPathsParentFirst(paths []string) {
	depth := func(p string) int { return strings.Count(filepath.ToSlash(filepath.Clean(p)), "/") }
	slices.SortFunc(paths, func(a, b string) int {
		return cmp.Or(cmp.Compare(depth(a), depth(b)), strings.Compare(a, b))
	})
}

func ompSessionIDFromFilename(base string) string {
	m := ompFilenameRe.FindStringSubmatch(base)
	if len(m) == 2 && session.ValidID(m[1]) {
		return m[1]
	}
	return ""
}

var errOmpHeaderTooLarge = pisession.ErrHeaderTooLarge

const ompLocalDir = "local"

func isOmpLocalDir(name string, stems map[string]bool) bool {
	return name == ompLocalDir && !stems[ompLocalDir]
}

func dirHasJSONLOrErr(ctx context.Context, dir string, depth int) bool {
	return scanForTranscripts(ctx, dir, depth, false)
}

func scanForTranscripts(ctx context.Context, dir string, depth int, inLocal bool) bool {
	if depth > 8 || ctx.Err() != nil {
		return true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	stems := map[string]bool{}
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".jsonl") {
			stems[strings.TrimSuffix(ent.Name(), ".jsonl")] = true
		}
	}
	for _, ent := range entries {
		if ctx.Err() != nil {
			return true
		}
		if ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		path := filepath.Join(dir, ent.Name())
		if ent.IsDir() {
			if scanForTranscripts(ctx, path, depth+1, inLocal || isOmpLocalDir(ent.Name(), stems)) {
				return true
			}
			continue
		}
		if !strings.HasSuffix(ent.Name(), ".jsonl") {
			continue
		}
		if inLocal {
			if hdr, err := peekOmpSessionHeader(path); hdr.Type == "session" || err != nil && !errors.Is(err, errOmpHeaderTooLarge) {
				return true
			}
			continue
		}
		if !isOmpChangesJournal(path, ent.Name()) {
			return true
		}
	}
	return false
}

func isOmpChangesJournal(path, name string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		if !strings.EqualFold(name, "changes.jsonl") {
			return false
		}
	} else if name != "changes.jsonl" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	var buf [512]byte
	n, err := f.Read(buf[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	head := bytes.TrimSpace(buf[:n])
	if len(head) == 0 {
		return false
	}
	if nl := bytes.IndexByte(head, '\n'); nl >= 0 {
		head = bytes.TrimSpace(head[:nl])
	}
	var kind struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(head, &kind) == nil && kind.Type != "" {
		return kind.Type == "change" || kind.Type == "commit"
	}
	return bytes.Contains(head, []byte(`"type":"change"`)) || bytes.Contains(head, []byte(`"type": "change"`)) ||
		bytes.Contains(head, []byte(`"type":"commit"`)) || bytes.Contains(head, []byte(`"type": "commit"`))
}

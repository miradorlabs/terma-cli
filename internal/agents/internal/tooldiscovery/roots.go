package tooldiscovery

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

const nixStoreRoot = "/nix/store"

var isRemoteDrive = osIsRemoteDrive

type rootEntry struct {
	logical          string
	resolved         string
	existingAncestor string
	ancestorLogical  string
	handle           *os.Root
	readOnly         bool
}

type RootSet struct {
	entries []rootEntry
	nixRoot *rootEntry
}

func (rs *RootSet) Close() {
	if rs == nil {
		return
	}
	for i := range rs.entries {
		if rs.entries[i].handle != nil {
			_ = rs.entries[i].handle.Close()
			rs.entries[i].handle = nil
		}
	}
	if rs.nixRoot != nil && rs.nixRoot.handle != nil {
		_ = rs.nixRoot.handle.Close()
		rs.nixRoot.handle = nil
	}
}

func IsNetworkPath(p string) bool {
	trimmed := strings.TrimSpace(p)
	if len(trimmed) < 2 {
		return false
	}
	if isPathSep(trimmed[0]) && isPathSep(trimmed[1]) {
		if len(trimmed) >= 4 && (trimmed[2] == '?' || trimmed[2] == '.') && isPathSep(trimmed[3]) {
			rest := trimmed[4:]
			if len(rest) >= 4 && strings.EqualFold(rest[:3], "UNC") && isPathSep(rest[3]) {
				return true
			}
			if len(rest) >= 2 && isASCIIAlpha(rest[0]) && rest[1] == ':' {
				return isRemoteDrive(strings.ToUpper(rest[:1]) + `:\`)
			}
			return true
		}
		return true
	}
	if isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return isRemoteDrive(strings.ToUpper(trimmed[:1]) + `:\`)
	}
	return false
}

func isPathSep(b byte) bool {
	return b == '/' || b == '\\'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func AllowedRoots(extra ...string) *RootSet {
	set := &RootSet{}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" && !IsNetworkPath(home) {
		set.addHomeRoot(home)
	}
	if runtime.GOOS != "windows" {
		if entry, ok := openRootNoSymlinks(nixStoreRoot, false); ok {
			entry.readOnly = true
			set.nixRoot = &entry
		}
	}
	for _, p := range extra {
		set.addExtraRoot(p)
	}
	return set
}

func (rs *RootSet) addHomeRoot(home string) {
	abs, err := filepath.Abs(home)
	if err != nil {
		return
	}
	abs = filepath.Clean(abs)
	if IsNetworkPath(abs) {
		return
	}
	resolved := abs
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		resolved = filepath.Clean(r)
		if IsNetworkPath(resolved) {
			return
		}
	}
	handle, err := os.OpenRoot(resolved)
	if err != nil {
		return
	}
	rs.entries = append(rs.entries, rootEntry{
		logical:  abs,
		resolved: resolved,
		handle:   handle,
		readOnly: procinfo.IsNixStorePath(resolved),
	})
}

func (rs *RootSet) addExtraRoot(p string) {
	if strings.TrimSpace(p) == "" || IsNetworkPath(p) {
		return
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return
	}
	abs = filepath.Clean(abs)
	if IsNetworkPath(abs) {
		return
	}
	for _, existing := range rs.entries {
		if WithinDir(abs, existing.logical) || WithinDir(abs, existing.resolved) {
			return
		}
	}
	entry, ok := openRootNoSymlinks(abs, true)
	if !ok {
		return
	}
	rs.entries = append(rs.entries, entry)
}

func openRootNoSymlinks(abs string, allowMissing bool) (rootEntry, bool) {
	volRoot, parts, ok := splitAbsPath(abs)
	if !ok || len(parts) == 0 {
		return rootEntry{}, false
	}
	cur, err := os.OpenRoot(volRoot)
	if err != nil {
		return rootEntry{}, false
	}
	logicalSoFar := volRoot
	resolvedSoFar := volRoot
	for i, part := range parts {
		info, statErr := cur.Lstat(part)
		if statErr != nil {
			if allowMissing && errors.Is(statErr, fs.ErrNotExist) && i > 0 {
				remaining := filepath.Join(parts[i:]...)
				return rootEntry{
					logical:          abs,
					resolved:         filepath.Join(resolvedSoFar, remaining),
					existingAncestor: resolvedSoFar,
					ancestorLogical:  logicalSoFar,
					handle:           cur,
					readOnly:         procinfo.IsNixStorePath(resolvedSoFar),
				}, true
			}
			_ = cur.Close()
			return rootEntry{}, false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if runtime.GOOS == "darwin" && i == 0 && (part == "var" || part == "tmp") {
				if nextRoot, stepped := stepDarwinSystemSymlink(cur, part); stepped {
					_ = cur.Close()
					cur = nextRoot
					logicalSoFar = filepath.Join(logicalSoFar, part)
					resolvedSoFar = filepath.Join(resolvedSoFar, "private", part)
					continue
				}
			}
			_ = cur.Close()
			return rootEntry{}, false
		}
		if !info.IsDir() {
			_ = cur.Close()
			return rootEntry{}, false
		}
		next, openErr := cur.OpenRoot(part)
		_ = cur.Close()
		if openErr != nil {
			return rootEntry{}, false
		}
		cur = next
		logicalSoFar = filepath.Join(logicalSoFar, part)
		resolvedSoFar = filepath.Join(resolvedSoFar, part)
	}
	return rootEntry{
		logical:  abs,
		resolved: resolvedSoFar,
		handle:   cur,
		readOnly: procinfo.IsNixStorePath(resolvedSoFar),
	}, true
}

func stepDarwinSystemSymlink(root *os.Root, part string) (*os.Root, bool) {
	target, err := root.Readlink(part)
	if err != nil || target != "private/"+part {
		return nil, false
	}
	privInfo, err := root.Lstat("private")
	if err != nil || privInfo.Mode()&os.ModeSymlink != 0 || !privInfo.IsDir() {
		return nil, false
	}
	privRoot, err := root.OpenRoot("private")
	if err != nil {
		return nil, false
	}
	subInfo, err := privRoot.Lstat(part)
	if err != nil || subInfo.Mode()&os.ModeSymlink != 0 || !subInfo.IsDir() {
		_ = privRoot.Close()
		return nil, false
	}
	subRoot, err := privRoot.OpenRoot(part)
	_ = privRoot.Close()
	if err != nil {
		return nil, false
	}
	return subRoot, true
}

func splitAbsPath(abs string) (string, []string, bool) {
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(abs)
		if vol == "" {
			return "", nil, false
		}
		volRoot := vol + string(filepath.Separator)
		rel, err := filepath.Rel(volRoot, abs)
		if err != nil || escapesRel(rel) {
			return "", nil, false
		}
		return volRoot, splitRelPath(rel), true
	}
	if !strings.HasPrefix(abs, "/") {
		return "", nil, false
	}
	return "/", splitRelPath(strings.TrimPrefix(abs, "/")), true
}

func (rs *RootSet) match(target string) (rootEntry, string, bool) {
	if rs == nil || strings.TrimSpace(target) == "" || IsNetworkPath(target) {
		return rootEntry{}, "", false
	}
	clean := filepath.Clean(target)
	if runtime.GOOS != "windows" && procinfo.IsNixStorePath(clean) {
		rel, err := filepath.Rel(nixStoreRoot, clean)
		if err == nil && !escapesRel(rel) {
			if rs.nixRoot != nil {
				return *rs.nixRoot, normalizeRel(rel), true
			}
			return rootEntry{
				logical:  nixStoreRoot,
				resolved: nixStoreRoot,
				readOnly: true,
			}, normalizeRel(rel), true
		}
	}
	var best rootEntry
	var bestRel string
	bestLen := -1
	for _, e := range rs.entries {
		if WithinDir(clean, e.logical) {
			if rel, err := filepath.Rel(e.logical, clean); err == nil && !escapesRel(rel) && len(e.logical) > bestLen {
				best, bestRel, bestLen = e, normalizeRel(rel), len(e.logical)
			}
		}
		if WithinDir(clean, e.resolved) {
			if rel, err := filepath.Rel(e.resolved, clean); err == nil && !escapesRel(rel) && len(e.resolved) > bestLen {
				best, bestRel, bestLen = e, normalizeRel(rel), len(e.resolved)
			}
		}
	}
	if bestLen < 0 {
		return rootEntry{}, "", false
	}
	return best, bestRel, true
}

func (rs *RootSet) allowsTarget(target string) bool {
	_, _, ok := rs.match(target)
	return ok
}

func WithinDir(target, root string) bool {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	cleanTarget := filepath.Clean(target)
	cleanRoot := filepath.Clean(root)
	if cleanTarget == cleanRoot {
		return true
	}
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	return err == nil && !escapesRel(rel)
}

func escapesRel(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel)
}

func normalizeRel(rel string) string {
	rel = filepath.Clean(rel)
	if rel == "" {
		return "."
	}
	return rel
}

func splitRelPath(rel string) []string {
	rel = normalizeRel(rel)
	if rel == "." {
		return nil
	}
	raw := strings.Split(rel, string(filepath.Separator))
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p != "" && p != "." {
			out = append(out, p)
		}
	}
	return out
}

func joinRel(prefix, part string) string {
	if prefix == "" || prefix == "." {
		return part
	}
	return filepath.Join(prefix, part)
}

func joinAbs(base, rel string) string {
	if rel == "" || rel == "." {
		return base
	}
	return filepath.Join(base, rel)
}

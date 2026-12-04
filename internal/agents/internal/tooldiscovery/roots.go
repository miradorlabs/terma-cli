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

type rootEntry struct {
	logical          string
	resolved         string
	existingAncestor string
	ancestorLogical  string
	readOnly         bool
}

type RootSet struct {
	entries []rootEntry
}

func IsNetworkPath(p string) bool {
	trimmed := strings.TrimSpace(p)
	if len(trimmed) < 2 {
		return false
	}
	if !isPathSep(trimmed[0]) || !isPathSep(trimmed[1]) {
		return false
	}
	if len(trimmed) >= 4 && (trimmed[2] == '?' || trimmed[2] == '.') && isPathSep(trimmed[3]) {
		rest := trimmed[4:]
		if len(rest) >= 4 && strings.EqualFold(rest[:3], "UNC") && isPathSep(rest[3]) {
			return true
		}
		if len(rest) >= 2 && isASCIIAlpha(rest[0]) && rest[1] == ':' {
			return false
		}
		return true
	}
	return true
}

func isPathSep(b byte) bool {
	return b == '/' || b == '\\'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func AllowedRoots(extra ...string) RootSet {
	var set RootSet
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" && !IsNetworkPath(home) {
		set.addHomeRoot(home)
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
	resolved := abs
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		resolved = filepath.Clean(r)
	}
	rs.entries = append(rs.entries, rootEntry{
		logical:  abs,
		resolved: resolved,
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
	for _, existing := range rs.entries {
		if withinDir(abs, existing.logical) || withinDir(abs, existing.resolved) {
			return
		}
	}
	info, err := os.Lstat(abs)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return
		}
		resolved, evalErr := filepath.EvalSymlinks(abs)
		if evalErr != nil {
			return
		}
		resolved = filepath.Clean(resolved)
		rs.entries = append(rs.entries, rootEntry{
			logical:  abs,
			resolved: resolved,
			readOnly: procinfo.IsNixStorePath(resolved),
		})
		return
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return
	}
	anc := filepath.Dir(abs)
	for {
		ancInfo, ancErr := os.Lstat(anc)
		if ancErr == nil {
			if ancInfo.Mode()&os.ModeSymlink != 0 || !ancInfo.IsDir() {
				return
			}
			ancResolved, evalErr := filepath.EvalSymlinks(anc)
			if evalErr != nil {
				return
			}
			ancResolved = filepath.Clean(ancResolved)
			suffix, relErr := filepath.Rel(anc, abs)
			if relErr != nil {
				return
			}
			rs.entries = append(rs.entries, rootEntry{
				logical:          abs,
				resolved:         filepath.Join(ancResolved, suffix),
				existingAncestor: ancResolved,
				ancestorLogical:  anc,
				readOnly:         procinfo.IsNixStorePath(ancResolved),
			})
			return
		}
		if !errors.Is(ancErr, fs.ErrNotExist) {
			return
		}
		parent := filepath.Dir(anc)
		if parent == anc {
			return
		}
		anc = parent
	}
}

func (rs RootSet) match(target string) (rootEntry, string, bool) {
	if strings.TrimSpace(target) == "" || IsNetworkPath(target) {
		return rootEntry{}, "", false
	}
	clean := filepath.Clean(target)
	if runtime.GOOS != "windows" && procinfo.IsNixStorePath(clean) {
		rel, err := filepath.Rel(nixStoreRoot, clean)
		if err == nil && !escapesRel(rel) {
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
		if withinDir(clean, e.logical) {
			if rel, err := filepath.Rel(e.logical, clean); err == nil && !escapesRel(rel) && len(e.logical) > bestLen {
				best, bestRel, bestLen = e, normalizeRel(rel), len(e.logical)
			}
		}
		if withinDir(clean, e.resolved) {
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

func (rs RootSet) allowsTarget(target string) bool {
	_, _, ok := rs.match(target)
	return ok
}

func withinDir(target, root string) bool {
	if root == "" {
		return false
	}
	if target == root {
		return true
	}
	rel, err := filepath.Rel(root, target)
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

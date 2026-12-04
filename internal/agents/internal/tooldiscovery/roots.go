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

type dirEntryMeta struct {
	dir                 bool
	symlink             bool
	regular             bool
	noWriteOrSearchBits bool
}

type rootEntry struct {
	logical          string
	resolved         string
	existingAncestor string
	ancestorLogical  string
	handle           *dirHandle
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
			rs.entries[i].handle.close()
			rs.entries[i].handle = nil
		}
	}
	if rs.nixRoot != nil && rs.nixRoot.handle != nil {
		rs.nixRoot.handle.close()
		rs.nixRoot.handle = nil
	}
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
	entry, ok := openHomeRoot(abs)
	if !ok {
		return
	}
	rs.entries = append(rs.entries, entry)
}

func openHomeRoot(abs string) (rootEntry, bool) {
	volRoot, parts, ok := splitAbsPathRaw(abs)
	if !ok || IsNetworkPath(volRoot) {
		return rootEntry{}, false
	}
	volHandle, err := openVolumeRoot(volRoot)
	if err != nil {
		return rootEntry{}, false
	}
	stack := []*dirHandle{volHandle}
	closeAll := func() {
		for i := len(stack) - 1; i >= 0; i-- {
			stack[i].close()
		}
		stack = nil
	}
	curVol := volRoot
	resolvedParts := make([]string, 0, len(parts))
	hops := maxSymlinkHops

	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(stack) > 1 {
				stack[len(stack)-1].close()
				stack = stack[:len(stack)-1]
				resolvedParts = resolvedParts[:len(resolvedParts)-1]
			}
			continue
		}
		cur := stack[len(stack)-1]
		next, openErr := cur.openChildDirNoFollow(part)
		if openErr == nil {
			stack = append(stack, next)
			resolvedParts = append(resolvedParts, part)
			continue
		}
		if !isSymlinkOrNotDirErr(openErr) {
			closeAll()
			return rootEntry{}, false
		}
		meta, statErr := cur.lstat(part)
		if statErr != nil || !meta.symlink {
			closeAll()
			return rootEntry{}, false
		}
		hops--
		if hops < 0 {
			closeAll()
			return rootEntry{}, false
		}
		linkTarget, readErr := cur.readlink(part)
		if readErr != nil || IsNetworkPath(linkTarget) {
			closeAll()
			return rootEntry{}, false
		}
		linkTarget = normalizeLocalDevicePath(linkTarget)
		if filepath.IsAbs(linkTarget) {
			newVol, targetParts, splitOK := splitAbsPathRaw(linkTarget)
			if !splitOK || IsNetworkPath(newVol) {
				closeAll()
				return rootEntry{}, false
			}
			newVolHandle, volErr := openVolumeRoot(newVol)
			if volErr != nil {
				closeAll()
				return rootEntry{}, false
			}
			closeAll()
			curVol = newVol
			stack = []*dirHandle{newVolHandle}
			resolvedParts = resolvedParts[:0]
			parts = append(targetParts, parts...)
			continue
		}
		parts = append(splitRawComponents(linkTarget), parts...)
	}

	finalHandle := stack[len(stack)-1]
	for i := len(stack) - 2; i >= 0; i-- {
		stack[i].close()
	}
	resolved := joinBaseParts(curVol, resolvedParts)
	if IsNetworkPath(resolved) {
		finalHandle.close()
		return rootEntry{}, false
	}
	return rootEntry{
		logical:  abs,
		resolved: resolved,
		handle:   finalHandle,
		readOnly: procinfo.IsNixStorePath(resolved),
	}, true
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
	volRoot, parts, ok := splitAbsPathRaw(abs)
	if !ok || len(parts) == 0 || IsNetworkPath(volRoot) {
		return rootEntry{}, false
	}
	cur, err := openVolumeRoot(volRoot)
	if err != nil {
		return rootEntry{}, false
	}
	logicalSoFar := volRoot
	resolvedSoFar := volRoot
	for i, part := range parts {
		if part == ".." {
			cur.close()
			return rootEntry{}, false
		}
		next, openErr := cur.openChildDirNoFollow(part)
		if openErr == nil {
			cur.close()
			cur = next
			logicalSoFar = filepath.Join(logicalSoFar, part)
			resolvedSoFar = filepath.Join(resolvedSoFar, part)
			continue
		}
		if allowMissing && errors.Is(openErr, fs.ErrNotExist) && i > 0 {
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
		if runtime.GOOS == "darwin" && i == 0 && (part == "var" || part == "tmp") && isSymlinkOrNotDirErr(openErr) {
			if nextRoot, stepped := stepDarwinSystemSymlink(cur, part); stepped {
				cur.close()
				cur = nextRoot
				logicalSoFar = filepath.Join(logicalSoFar, part)
				resolvedSoFar = filepath.Join(resolvedSoFar, "private", part)
				continue
			}
		}
		cur.close()
		return rootEntry{}, false
	}
	return rootEntry{
		logical:  abs,
		resolved: resolvedSoFar,
		handle:   cur,
		readOnly: procinfo.IsNixStorePath(resolvedSoFar),
	}, true
}

func stepDarwinSystemSymlink(root *dirHandle, part string) (*dirHandle, bool) {
	target, err := root.readlink(part)
	if err != nil || target != "private/"+part {
		return nil, false
	}
	privDir, err := root.openChildDirNoFollow("private")
	if err != nil {
		return nil, false
	}
	subDir, err := privDir.openChildDirNoFollow(part)
	privDir.close()
	if err != nil {
		return nil, false
	}
	return subDir, true
}

func (rs *RootSet) matchRaw(target string) (rootEntry, []string, bool) {
	if rs == nil || strings.TrimSpace(target) == "" || IsNetworkPath(target) {
		return rootEntry{}, nil, false
	}
	targetVol, targetParts, ok := splitAbsPathRaw(target)
	if !ok {
		return rootEntry{}, nil, false
	}
	if runtime.GOOS != "windows" {
		if rem, _, matched := matchPrefixComponents(targetVol, targetParts, nixStoreRoot); matched {
			if rs.nixRoot != nil {
				return *rs.nixRoot, rem, true
			}
			return rootEntry{
				logical:  nixStoreRoot,
				resolved: nixStoreRoot,
				readOnly: true,
			}, rem, true
		}
	}
	var best rootEntry
	var bestParts []string
	bestLen := -1
	for _, e := range rs.entries {
		if rem, score, matched := matchPrefixComponents(targetVol, targetParts, e.logical); matched && score > bestLen {
			best, bestParts, bestLen = e, rem, score
		}
		if rem, score, matched := matchPrefixComponents(targetVol, targetParts, e.resolved); matched && score > bestLen {
			best, bestParts, bestLen = e, rem, score
		}
	}
	if bestLen < 0 {
		return rootEntry{}, nil, false
	}
	return best, bestParts, true
}

func (rs *RootSet) allowsTarget(target string) bool {
	_, _, ok := rs.matchRaw(target)
	return ok
}

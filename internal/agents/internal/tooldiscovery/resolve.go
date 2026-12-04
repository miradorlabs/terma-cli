package tooldiscovery

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const maxSymlinkHops = 40

type resolvedTarget struct {
	root          *os.Root
	rel           string
	logicalTarget string
	absTarget     string
	readOnly      bool
	exists        bool
	brokenSymlink bool
	escaped       bool
	info          fs.FileInfo
}

func nextSymlinkRemaining(cur, added int) int {
	if cur > 0 {
		return cur - 1 + added
	}
	return added
}

func switchTargetRoot(roots *RootSet, absTarget, logicalMatched string) (*os.Root, rootEntry, []string, resolvedTarget, bool) {
	nextEntry, nextRelPath, matched := roots.match(absTarget)
	if !matched || nextEntry.existingAncestor != "" {
		return nil, rootEntry{}, nil, resolvedTarget{escaped: true, logicalTarget: logicalMatched}, false
	}
	if nextEntry.handle == nil {
		return nil, rootEntry{}, nil, resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}, false
	}
	return nextEntry.handle, nextEntry, splitRelPath(nextRelPath), resolvedTarget{}, true
}

func resolvePath(path string, roots *RootSet, allowMissing bool) (resolvedTarget, error) {
	if strings.TrimSpace(path) == "" || IsNetworkPath(path) {
		return resolvedTarget{}, fs.ErrInvalid
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return resolvedTarget{}, err
	}
	if IsNetworkPath(abs) {
		return resolvedTarget{}, fs.ErrInvalid
	}
	entry, rel, ok := roots.match(abs)
	if !ok {
		return resolvedTarget{escaped: true, logicalTarget: abs}, nil
	}
	if entry.handle == nil {
		if !allowMissing {
			return resolvedTarget{exists: false, logicalTarget: abs}, nil
		}
		return resolvedTarget{logicalTarget: abs}, fs.ErrNotExist
	}
	if entry.existingAncestor != "" {
		if !allowMissing {
			return resolvedTarget{exists: false, logicalTarget: abs}, nil
		}
		info, statErr := entry.handle.Stat(".")
		if statErr != nil {
			return resolvedTarget{logicalTarget: entry.ancestorLogical}, statErr
		}
		return resolvedTarget{
			root:          entry.handle,
			rel:           ".",
			logicalTarget: entry.ancestorLogical,
			absTarget:     entry.existingAncestor,
			readOnly:      entry.readOnly,
			exists:        true,
			info:          info,
		}, nil
	}
	curRoot := entry.handle
	curEntry := entry
	curPrefix := "."
	logicalMatched := entry.logical
	parts := splitRelPath(rel)
	hops := maxSymlinkHops
	symlinkTargetRemaining := 0
	var lastInfo fs.FileInfo

	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			combined := filepath.Clean(filepath.Join(curPrefix, ".."))
			if escapesRel(combined) {
				nextRoot, nextEntry, targetParts, early, switched := switchTargetRoot(roots, filepath.Join(curEntry.resolved, combined), logicalMatched)
				if !switched {
					return early, nil
				}
				curRoot, curEntry, curPrefix, lastInfo = nextRoot, nextEntry, ".", nil
				parts = append(targetParts, parts...)
				if symlinkTargetRemaining > 0 {
					symlinkTargetRemaining = nextSymlinkRemaining(symlinkTargetRemaining, len(targetParts))
				}
			} else {
				curPrefix = normalizeRel(combined)
				if symlinkTargetRemaining > 0 {
					symlinkTargetRemaining--
				}
			}
			continue
		}
		nextRel := joinRel(curPrefix, part)
		nextLogical := logicalMatched
		if symlinkTargetRemaining == 0 {
			nextLogical = filepath.Join(logicalMatched, part)
		}
		info, statErr := curRoot.Lstat(nextRel)
		if statErr != nil {
			if errors.Is(statErr, fs.ErrNotExist) {
				if symlinkTargetRemaining > 0 {
					return resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}, nil
				}
				if !allowMissing {
					return resolvedTarget{exists: false, logicalTarget: nextLogical}, nil
				}
				if lastInfo == nil {
					rootInfo, rootErr := curRoot.Stat(curPrefix)
					if rootErr != nil {
						return resolvedTarget{logicalTarget: logicalMatched}, rootErr
					}
					lastInfo = rootInfo
				}
				return resolvedTarget{
					root:          curRoot,
					rel:           curPrefix,
					logicalTarget: logicalMatched,
					absTarget:     joinAbs(curEntry.resolved, curPrefix),
					readOnly:      curEntry.readOnly,
					exists:        true,
					info:          lastInfo,
				}, nil
			}
			return resolvedTarget{logicalTarget: nextLogical}, statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if symlinkTargetRemaining == 0 {
				logicalMatched = nextLogical
			}
			hops--
			if hops < 0 {
				return resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}, nil
			}
			linkTarget, readErr := curRoot.Readlink(nextRel)
			if readErr != nil {
				return resolvedTarget{logicalTarget: logicalMatched}, readErr
			}
			if IsNetworkPath(linkTarget) {
				return resolvedTarget{escaped: true, logicalTarget: logicalMatched}, nil
			}
			if filepath.IsAbs(linkTarget) {
				nextRoot, nextEntry, targetParts, early, switched := switchTargetRoot(roots, linkTarget, logicalMatched)
				if !switched {
					return early, nil
				}
				curRoot, curEntry, curPrefix, lastInfo = nextRoot, nextEntry, ".", nil
				parts = append(targetParts, parts...)
				symlinkTargetRemaining = nextSymlinkRemaining(symlinkTargetRemaining, len(targetParts))
				continue
			}
			combined := filepath.Clean(filepath.Join(curPrefix, linkTarget))
			if escapesRel(combined) {
				nextRoot, nextEntry, targetParts, early, switched := switchTargetRoot(roots, filepath.Join(curEntry.resolved, combined), logicalMatched)
				if !switched {
					return early, nil
				}
				curRoot, curEntry, curPrefix, lastInfo = nextRoot, nextEntry, ".", nil
				parts = append(targetParts, parts...)
				symlinkTargetRemaining = nextSymlinkRemaining(symlinkTargetRemaining, len(targetParts))
				continue
			}
			curPrefix, lastInfo = ".", nil
			targetParts := splitRelPath(combined)
			parts = append(targetParts, parts...)
			symlinkTargetRemaining = nextSymlinkRemaining(symlinkTargetRemaining, len(targetParts))
			continue
		}
		curPrefix = nextRel
		lastInfo = info
		if symlinkTargetRemaining > 0 {
			symlinkTargetRemaining--
		} else {
			logicalMatched = nextLogical
		}
		if len(parts) > 0 && !info.IsDir() {
			if !allowMissing {
				return resolvedTarget{exists: false, logicalTarget: logicalMatched}, nil
			}
			return resolvedTarget{
				root:          curRoot,
				rel:           curPrefix,
				logicalTarget: logicalMatched,
				absTarget:     joinAbs(curEntry.resolved, curPrefix),
				readOnly:      curEntry.readOnly,
				exists:        true,
				info:          info,
			}, nil
		}
	}

	if lastInfo == nil {
		rootInfo, statErr := curRoot.Stat(curPrefix)
		if statErr != nil {
			return resolvedTarget{logicalTarget: logicalMatched}, statErr
		}
		lastInfo = rootInfo
	}
	return resolvedTarget{
		root:          curRoot,
		rel:           curPrefix,
		logicalTarget: logicalMatched,
		absTarget:     joinAbs(curEntry.resolved, curPrefix),
		readOnly:      curEntry.readOnly,
		exists:        true,
		info:          lastInfo,
	}, nil
}

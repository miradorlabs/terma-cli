package tooldiscovery

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
)

const maxSymlinkHops = 40

type resolvedTarget struct {
	dir           *dirHandle
	parent        *dirHandle
	leaf          string
	logicalTarget string
	absTarget     string
	readOnly      bool
	exists        bool
	notDir        bool
	brokenSymlink bool
	escaped       bool
}

func (r *resolvedTarget) close() {
	if r == nil {
		return
	}
	if r.dir != nil {
		r.dir.close()
		r.dir = nil
	}
	if r.parent != nil {
		r.parent.close()
		r.parent = nil
	}
}

func nextSymlinkRemaining(cur, added int) int {
	if cur > 0 {
		return cur - 1 + added
	}
	return added
}

func switchTargetRoot(roots *RootSet, target, logicalMatched string) (rootEntry, []string, resolvedTarget, bool) {
	nextEntry, nextParts, matched := roots.matchRaw(target)
	if !matched || nextEntry.existingAncestor != "" {
		return rootEntry{}, nil, resolvedTarget{escaped: true, logicalTarget: logicalMatched}, false
	}
	if nextEntry.handle == nil {
		return rootEntry{}, nil, resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}, false
	}
	return nextEntry, nextParts, resolvedTarget{}, true
}

type parentSwitchResult struct {
	entry          rootEntry
	remParts       []string
	remainingParts []string
	consumed       int
	extraLogical   []string
	early          resolvedTarget
	ok             bool
}

func resolveParentSwitch(roots *RootSet, curResolved string, parts []string, symlinkTargetRemaining int, logicalMatched string) parentSwitchResult {
	base := filepath.Dir(curResolved)
	if base == curResolved {
		return parentSwitchResult{early: resolvedTarget{escaped: true, logicalTarget: logicalMatched}}
	}
	trySwitch := func(candidate string, idxAfter, consumed int, extraLogical []string) (parentSwitchResult, bool) {
		nextEntry, rem, matched := roots.matchRaw(candidate)
		if !matched || nextEntry.existingAncestor != "" {
			return parentSwitchResult{}, false
		}
		if nextEntry.handle == nil {
			return parentSwitchResult{early: resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}}, true
		}
		return parentSwitchResult{
			entry:          nextEntry,
			remParts:       rem,
			remainingParts: parts[idxAfter:],
			consumed:       consumed,
			extraLogical:   extraLogical,
			ok:             true,
		}, true
	}

	consumed := 1
	if res, done := trySwitch(base, 0, consumed, nil); done {
		return res
	}
	idx := 0
	var extraLogical []string
	for idx < len(parts) && (parts[idx] == ".." || parts[idx] == ".") {
		p := parts[idx]
		idx++
		consumed++
		if p == "." {
			continue
		}
		parent := filepath.Dir(base)
		if parent == base {
			return parentSwitchResult{early: resolvedTarget{escaped: true, logicalTarget: logicalMatched}}
		}
		base = parent
		if res, done := trySwitch(base, idx, consumed, extraLogical); done {
			return res
		}
	}
	candidate := base
	for i := idx; i < len(parts); i++ {
		p := parts[i]
		if p == ".." {
			break
		}
		consumed++
		if p == "." {
			continue
		}
		if consumed > symlinkTargetRemaining {
			extraLogical = append(extraLogical, p)
		}
		candidate = filepath.Join(candidate, p)
		if res, done := trySwitch(candidate, i+1, consumed, extraLogical); done {
			return res
		}
	}
	return parentSwitchResult{early: resolvedTarget{escaped: true, logicalTarget: logicalMatched}}
}

func resolvePath(path string, roots *RootSet, allowMissing bool) (resolvedTarget, error) {
	if strings.TrimSpace(path) == "" || IsNetworkPath(path) {
		return resolvedTarget{}, fs.ErrInvalid
	}
	mustBeDir := pathRequiresDir(path)
	abs, err := filepath.Abs(path)
	if err != nil {
		return resolvedTarget{}, err
	}
	if IsNetworkPath(abs) {
		return resolvedTarget{}, fs.ErrInvalid
	}
	entry, parts, ok := roots.matchRaw(abs)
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
		cloned, cloneErr := entry.handle.clone()
		if cloneErr != nil {
			return resolvedTarget{logicalTarget: entry.ancestorLogical}, cloneErr
		}
		return resolvedTarget{
			dir:           cloned,
			logicalTarget: entry.ancestorLogical,
			absTarget:     entry.existingAncestor,
			readOnly:      entry.readOnly,
			exists:        true,
		}, nil
	}

	curEntry := entry
	stack := []*dirHandle{entry.handle}
	closeOwned := func() {
		for i := len(stack) - 1; i >= 1; i-- {
			stack[i].close()
		}
		stack = stack[:1]
	}
	defer func() { closeOwned() }()

	takeTopHandle := func() (*dirHandle, error) {
		if len(stack) == 1 {
			return stack[0].clone()
		}
		top := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		return top, nil
	}

	var curParts []string
	logicalMatched := entry.logical
	hops := maxSymlinkHops
	symlinkTargetRemaining := 0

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
				curParts = curParts[:len(curParts)-1]
				if symlinkTargetRemaining > 0 {
					symlinkTargetRemaining--
				}
				continue
			}
			sw := resolveParentSwitch(roots, curEntry.resolved, parts, symlinkTargetRemaining, logicalMatched)
			if !sw.ok {
				return sw.early, nil
			}
			closeOwned()
			curEntry = sw.entry
			stack = []*dirHandle{sw.entry.handle}
			curParts = curParts[:0]
			for _, lp := range sw.extraLogical {
				logicalMatched = filepath.Join(logicalMatched, lp)
			}
			parts = append(sw.remParts, sw.remainingParts...)
			if symlinkTargetRemaining > 0 {
				rem := max(symlinkTargetRemaining-sw.consumed, 0)
				symlinkTargetRemaining = rem + len(sw.remParts)
			}
			continue
		}

		nextLogical := logicalMatched
		if symlinkTargetRemaining == 0 {
			nextLogical = filepath.Join(logicalMatched, part)
		}
		cur := stack[len(stack)-1]
		nextDir, openErr := cur.openChildDirNoFollow(part)
		if openErr == nil {
			stack = append(stack, nextDir)
			curParts = append(curParts, part)
			if symlinkTargetRemaining > 0 {
				symlinkTargetRemaining--
			} else {
				logicalMatched = nextLogical
			}
			continue
		}

		if errors.Is(openErr, fs.ErrNotExist) {
			if symlinkTargetRemaining > 0 {
				return resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}, nil
			}
			if !allowMissing {
				return resolvedTarget{exists: false, logicalTarget: nextLogical}, nil
			}
			top, cloneErr := takeTopHandle()
			if cloneErr != nil {
				return resolvedTarget{logicalTarget: logicalMatched}, cloneErr
			}
			return resolvedTarget{
				dir:           top,
				logicalTarget: logicalMatched,
				absTarget:     joinBaseParts(curEntry.resolved, curParts),
				readOnly:      curEntry.readOnly,
				exists:        true,
			}, nil
		}

		if isSymlinkOrNotDirErr(openErr) {
			meta, statErr := cur.lstat(part)
			if statErr != nil {
				if errors.Is(statErr, fs.ErrNotExist) {
					if symlinkTargetRemaining > 0 {
						return resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}, nil
					}
					if !allowMissing {
						return resolvedTarget{exists: false, logicalTarget: nextLogical}, nil
					}
					top, cloneErr := takeTopHandle()
					if cloneErr != nil {
						return resolvedTarget{logicalTarget: logicalMatched}, cloneErr
					}
					return resolvedTarget{
						dir:           top,
						logicalTarget: logicalMatched,
						absTarget:     joinBaseParts(curEntry.resolved, curParts),
						readOnly:      curEntry.readOnly,
						exists:        true,
					}, nil
				}
				return resolvedTarget{logicalTarget: nextLogical}, statErr
			}
			if meta.symlink {
				if symlinkTargetRemaining == 0 {
					logicalMatched = nextLogical
				}
				hops--
				if hops < 0 {
					return resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}, nil
				}
				linkTarget, readErr := cur.readlink(part)
				if readErr != nil {
					return resolvedTarget{logicalTarget: logicalMatched}, readErr
				}
				if IsNetworkPath(linkTarget) {
					return resolvedTarget{escaped: true, logicalTarget: logicalMatched}, nil
				}
				linkTarget = normalizeLocalDevicePath(linkTarget)
				if len(parts) == 0 && pathRequiresDir(linkTarget) {
					mustBeDir = true
				}
				if filepath.IsAbs(linkTarget) {
					nextEntry, targetParts, early, switched := switchTargetRoot(roots, linkTarget, logicalMatched)
					if !switched {
						return early, nil
					}
					closeOwned()
					curEntry = nextEntry
					stack = []*dirHandle{nextEntry.handle}
					curParts = curParts[:0]
					parts = append(targetParts, parts...)
					symlinkTargetRemaining = nextSymlinkRemaining(symlinkTargetRemaining, len(targetParts))
					continue
				}
				targetParts := splitRawComponents(linkTarget)
				parts = append(targetParts, parts...)
				symlinkTargetRemaining = nextSymlinkRemaining(symlinkTargetRemaining, len(targetParts))
				continue
			}
			if meta.dir {
				return resolvedTarget{logicalTarget: nextLogical}, fs.ErrInvalid
			}
			if len(parts) > 0 || mustBeDir {
				if symlinkTargetRemaining > 0 {
					return resolvedTarget{brokenSymlink: true, logicalTarget: logicalMatched}, nil
				}
				if !allowMissing {
					return resolvedTarget{exists: false, logicalTarget: nextLogical}, nil
				}
				return resolvedTarget{
					logicalTarget: nextLogical,
					absTarget:     filepath.Join(joinBaseParts(curEntry.resolved, curParts), part),
					readOnly:      curEntry.readOnly,
					exists:        true,
					notDir:        true,
				}, nil
			}
			parent, cloneErr := takeTopHandle()
			if cloneErr != nil {
				return resolvedTarget{logicalTarget: nextLogical}, cloneErr
			}
			if symlinkTargetRemaining == 0 {
				logicalMatched = nextLogical
			}
			return resolvedTarget{
				parent:        parent,
				leaf:          part,
				logicalTarget: logicalMatched,
				absTarget:     filepath.Join(joinBaseParts(curEntry.resolved, curParts), part),
				readOnly:      curEntry.readOnly,
				exists:        true,
				notDir:        true,
			}, nil
		}

		return resolvedTarget{logicalTarget: nextLogical}, openErr
	}

	top, cloneErr := takeTopHandle()
	if cloneErr != nil {
		return resolvedTarget{logicalTarget: logicalMatched}, cloneErr
	}
	return resolvedTarget{
		dir:           top,
		logicalTarget: logicalMatched,
		absTarget:     joinBaseParts(curEntry.resolved, curParts),
		readOnly:      curEntry.readOnly,
		exists:        true,
	}, nil
}

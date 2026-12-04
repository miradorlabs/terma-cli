package tooldiscovery

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
)

type pathWalkStatus int

const (
	pathWalkOK pathWalkStatus = iota
	pathWalkMissing
	pathWalkNotDir
	pathWalkBrokenSymlink
	pathWalkNetwork
	pathWalkPermission
	pathWalkUnavailable
)

type pathWalkResult struct {
	status       pathWalkStatus
	resolved     string
	nearestExist string
	info         fs.FileInfo
	err          error
}

func IsNetworkPath(p string) bool {
	trimmed := strings.TrimSpace(p)
	if len(trimmed) < 2 {
		return false
	}
	if len(trimmed) >= 4 && isPathSep(trimmed[0]) && trimmed[1] == '?' && trimmed[2] == '?' && isPathSep(trimmed[3]) {
		return isDeviceRestRemote(trimmed[4:])
	}
	if isPathSep(trimmed[0]) && isPathSep(trimmed[1]) {
		if len(trimmed) >= 4 && (trimmed[2] == '?' || trimmed[2] == '.') && isPathSep(trimmed[3]) {
			return isDeviceRestRemote(trimmed[4:])
		}
		return true
	}
	if isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return isRemoteDrive(strings.ToUpper(trimmed[:1]) + `:\`)
	}
	return false
}

func isDriveRelativePath(p string) bool {
	trimmed := strings.TrimSpace(p)
	if len(trimmed) < 2 {
		return false
	}
	if isASCIIAlpha(trimmed[0]) && trimmed[1] == ':' {
		return len(trimmed) == 2 || !isPathSep(trimmed[2])
	}
	return false
}

func isDeviceRestRemote(rest string) bool {
	if len(rest) >= 4 && strings.EqualFold(rest[:3], "UNC") && isPathSep(rest[3]) {
		return true
	}
	if len(rest) >= 2 && isASCIIAlpha(rest[0]) && rest[1] == ':' {
		return isRemoteDrive(strings.ToUpper(rest[:1]) + `:\`)
	}
	return true
}

func isPathSep(b byte) bool {
	return b == '/' || b == '\\'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func hasNetworkSymlinkHop(path string) bool {
	return walkSafePath(path).status == pathWalkNetwork
}

func walkSafePath(raw string) pathWalkResult {
	if strings.TrimSpace(raw) == "" {
		return pathWalkResult{status: pathWalkUnavailable}
	}
	if IsNetworkPath(raw) {
		return pathWalkResult{status: pathWalkNetwork}
	}
	if isDriveRelativePath(raw) {
		return pathWalkResult{status: pathWalkUnavailable}
	}
	hops := 0
	return walkRawPath("", raw, &hops)
}

func walkRawPath(base, raw string, hops *int) pathWalkResult {
	if strings.TrimSpace(raw) == "" {
		return pathWalkResult{status: pathWalkUnavailable}
	}
	if IsNetworkPath(raw) {
		return pathWalkResult{status: pathWalkNetwork}
	}
	if isDriveRelativePath(raw) {
		return pathWalkResult{status: pathWalkUnavailable}
	}
	root, parts, abs, trailingSep := splitRootAndComponents(raw)
	if !abs && root != "" {
		return pathWalkResult{status: pathWalkUnavailable}
	}
	cur := base
	switch {
	case abs:
		cur = root
		if filepath.Separator == '\\' && filepath.VolumeName(cur) == "" {
			cwd, err := os.Getwd()
			if err != nil {
				return pathWalkResult{status: pathWalkUnavailable, err: err}
			}
			cur = filepath.VolumeName(cwd) + cur
		}
	case cur == "":
		cwd, err := os.Getwd()
		if err != nil {
			return pathWalkResult{status: pathWalkUnavailable, err: err}
		}
		cwdRes := walkRawPath("", cwd, hops)
		if cwdRes.status != pathWalkOK {
			return cwdRes
		}
		cur = cwdRes.resolved
	}
	if IsNetworkPath(cur) {
		return pathWalkResult{status: pathWalkNetwork}
	}

	nearestExist := cur
	var lastInfo fs.FileInfo
	sep := string(filepath.Separator)

	for i, part := range parts {
		if part == "." {
			continue
		}
		if part == ".." {
			cur = filepath.Dir(cur)
			nearestExist = cur
			lastInfo = nil
			if IsNetworkPath(cur) {
				return pathWalkResult{status: pathWalkNetwork}
			}
			continue
		}
		var next string
		if strings.HasSuffix(cur, sep) {
			next = cur + part
		} else {
			next = cur + sep + part
		}
		if IsNetworkPath(next) {
			return pathWalkResult{status: pathWalkNetwork}
		}
		info, err := lstatPath(next)
		if err != nil {
			switch {
			case errors.Is(err, fs.ErrNotExist):
				return pathWalkResult{status: pathWalkMissing, nearestExist: nearestExist, err: err}
			case isSymlinkLoop(err):
				return pathWalkResult{status: pathWalkBrokenSymlink, nearestExist: nearestExist, err: err}
			case config.IsReadOnly(config.WrapReadOnly(next, err)):
				return pathWalkResult{status: pathWalkPermission, nearestExist: nearestExist, err: err}
			default:
				return pathWalkResult{status: pathWalkUnavailable, nearestExist: nearestExist, err: err}
			}
		}
		if isLinkFileInfo(info) {
			*hops++
			if *hops > maxSymlinkHops {
				return pathWalkResult{status: pathWalkBrokenSymlink, nearestExist: nearestExist}
			}
			target, readErr := readlinkPath(next)
			if readErr != nil {
				return pathWalkResult{status: pathWalkUnavailable, nearestExist: nearestExist, err: readErr}
			}
			if IsNetworkPath(target) {
				return pathWalkResult{status: pathWalkNetwork}
			}
			if isDriveRelativePath(target) {
				return pathWalkResult{status: pathWalkUnavailable, nearestExist: nearestExist}
			}
			sub := walkRawPath(cur, target, hops)
			switch sub.status {
			case pathWalkOK:
				if i < len(parts)-1 && sub.info != nil && !sub.info.IsDir() {
					return pathWalkResult{status: pathWalkNotDir, nearestExist: sub.resolved, info: sub.info}
				}
				cur = sub.resolved
				nearestExist = cur
				lastInfo = sub.info
				continue
			case pathWalkNetwork:
				return pathWalkResult{status: pathWalkNetwork}
			case pathWalkMissing, pathWalkBrokenSymlink, pathWalkNotDir:
				return pathWalkResult{status: pathWalkBrokenSymlink, nearestExist: nearestExist, err: sub.err}
			case pathWalkPermission:
				return pathWalkResult{status: pathWalkPermission, nearestExist: nearestExist, err: sub.err}
			default:
				return pathWalkResult{status: pathWalkUnavailable, nearestExist: nearestExist, err: sub.err}
			}
		}
		if i < len(parts)-1 && !info.IsDir() {
			return pathWalkResult{status: pathWalkNotDir, nearestExist: next, info: info}
		}
		cur = next
		nearestExist = cur
		lastInfo = info
	}

	if trailingSep && lastInfo != nil && !lastInfo.IsDir() {
		return pathWalkResult{status: pathWalkNotDir, nearestExist: cur, info: lastInfo}
	}
	return pathWalkResult{status: pathWalkOK, resolved: cur, nearestExist: cur, info: lastInfo}
}

func splitRootAndComponents(p string) (string, []string, bool, bool) {
	vol := filepath.VolumeName(p)
	rest := p[len(vol):]
	abs := false
	root := vol
	trailingSep := len(rest) > 0 && os.IsPathSeparator(rest[len(rest)-1])
	if len(rest) > 0 && os.IsPathSeparator(rest[0]) {
		abs = true
		root = vol + string(filepath.Separator)
		for len(rest) > 0 && os.IsPathSeparator(rest[0]) {
			rest = rest[1:]
		}
		trailingSep = len(rest) > 0 && os.IsPathSeparator(rest[len(rest)-1])
	}
	var parts []string
	start := 0
	for i := 0; i <= len(rest); i++ {
		if i == len(rest) || os.IsPathSeparator(rest[i]) {
			if i > start {
				parts = append(parts, rest[start:i])
			}
			start = i + 1
		}
	}
	return root, parts, abs, trailingSep
}

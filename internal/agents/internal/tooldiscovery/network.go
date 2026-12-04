package tooldiscovery

import (
	"os"
	"path/filepath"
	"strings"
)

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
	if strings.TrimSpace(path) == "" {
		return false
	}
	if IsNetworkPath(path) {
		return true
	}
	hops := 0
	_, isNet, _ := walkRawPath("", path, &hops)
	return isNet
}

func walkRawPath(base, raw string, hops *int) (string, bool, bool) {
	if strings.TrimSpace(raw) == "" {
		return base, false, false
	}
	if IsNetworkPath(raw) {
		return "", true, false
	}
	root, parts, abs := splitRootAndComponents(raw)
	cur := base
	switch {
	case abs:
		cur = root
	case cur == "":
		if root != "" {
			cur = root
		} else {
			cwd, err := os.Getwd()
			if err != nil {
				return "", false, false
			}
			cur = cwd
		}
	}
	if IsNetworkPath(cur) {
		return "", true, false
	}

	sep := string(filepath.Separator)
	for i, part := range parts {
		if part == "." {
			continue
		}
		if part == ".." {
			cur = filepath.Dir(cur)
			if IsNetworkPath(cur) {
				return "", true, false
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
			return "", true, false
		}
		info, err := lstatPath(next)
		if err != nil {
			return "", false, false
		}
		if isLinkFileInfo(info) {
			*hops++
			if *hops > maxSymlinkHops {
				return "", false, false
			}
			target, readErr := readlinkPath(next)
			if readErr != nil {
				return "", false, false
			}
			if IsNetworkPath(target) {
				return "", true, false
			}
			resolvedTarget, isNet, ok := walkRawPath(cur, target, hops)
			if isNet {
				return "", true, false
			}
			if !ok {
				return "", false, false
			}
			cur = resolvedTarget
			continue
		}
		if i < len(parts)-1 && !info.IsDir() {
			return "", false, false
		}
		cur = next
	}
	return cur, false, true
}

func splitRootAndComponents(p string) (string, []string, bool) {
	vol := filepath.VolumeName(p)
	rest := p[len(vol):]
	abs := false
	root := vol
	if len(rest) > 0 && os.IsPathSeparator(rest[0]) {
		abs = true
		root = vol + string(filepath.Separator)
		for len(rest) > 0 && os.IsPathSeparator(rest[0]) {
			rest = rest[1:]
		}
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
	return root, parts, abs
}

package tooldiscovery

import (
	"path/filepath"
	"runtime"
	"strings"
)

var isRemoteDrive = osIsRemoteDrive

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

func normalizeLocalDevicePath(p string) string {
	if runtime.GOOS != "windows" {
		return p
	}
	if len(p) >= 6 && (strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\??\`)) && isASCIIAlpha(p[4]) && p[5] == ':' {
		return p[4:]
	}
	return p
}

func pathRequiresDir(p string) bool {
	if p == "" {
		return false
	}
	if isNativePathSep(p[len(p)-1]) {
		return true
	}
	if p == "." || p == ".." {
		return true
	}
	if strings.HasSuffix(p, "/.") || strings.HasSuffix(p, "/..") {
		return true
	}
	if runtime.GOOS == "windows" && (strings.HasSuffix(p, `\.`) || strings.HasSuffix(p, `\..`)) {
		return true
	}
	return false
}

func isPathSep(b byte) bool {
	return b == '/' || b == '\\'
}

func isNativePathSep(b byte) bool {
	if runtime.GOOS == "windows" {
		return b == '/' || b == '\\'
	}
	return b == '/'
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func splitAbsPathRaw(p string) (string, []string, bool) {
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(p)
		if vol == "" {
			return "", nil, false
		}
		rest := p[len(vol):]
		if len(rest) > 0 && !isNativePathSep(rest[0]) {
			return "", nil, false
		}
		return vol + string(filepath.Separator), splitRawComponents(rest), true
	}
	if !strings.HasPrefix(p, "/") {
		return "", nil, false
	}
	return "/", splitRawComponents(strings.TrimPrefix(p, "/")), true
}

func splitRawComponents(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || isNativePathSep(s[i]) {
			part := s[start:i]
			if part != "" && part != "." {
				out = append(out, part)
			}
			start = i + 1
		}
	}
	return out
}

func matchPrefixComponents(targetVol string, targetParts []string, rootPath string) ([]string, int, bool) {
	rootVol, rootParts, ok := splitAbsPathRaw(rootPath)
	if !ok {
		return nil, 0, false
	}
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(targetVol, rootVol) {
			return nil, 0, false
		}
	} else if targetVol != rootVol {
		return nil, 0, false
	}
	if len(targetParts) < len(rootParts) {
		return nil, 0, false
	}
	for i, rp := range rootParts {
		if runtime.GOOS == "windows" {
			if !strings.EqualFold(targetParts[i], rp) {
				return nil, 0, false
			}
		} else if targetParts[i] != rp {
			return nil, 0, false
		}
	}
	rem := make([]string, len(targetParts)-len(rootParts))
	copy(rem, targetParts[len(rootParts):])
	return rem, len(rootPath), true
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

func joinBaseParts(base string, parts []string) string {
	if len(parts) == 0 {
		return base
	}
	all := make([]string, 0, len(parts)+1)
	all = append(all, base)
	all = append(all, parts...)
	return filepath.Join(all...)
}

package config

import "path/filepath"

func SamePath(a, b string) bool { return a == b || realPath(a) == realPath(b) }

func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return filepath.Clean(path)
}

func PathKey[V any](records map[string]V, path string) string {
	if _, ok := records[path]; ok {
		return path
	}
	for key := range records {
		if SamePath(key, path) {
			return key
		}
	}
	return path
}

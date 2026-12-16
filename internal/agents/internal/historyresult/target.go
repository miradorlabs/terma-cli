package historyresult

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/gitx"
)

type AdmitPath func(cwd, target string, isDir bool) bool

func absolute(base, raw string) (string, bool) {
	if strings.HasPrefix(raw, "file://") {
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || (u.Host != "" && !strings.EqualFold(u.Host, "localhost")) || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
			return "", false
		}
		raw = u.Path
		if runtime.GOOS == "windows" && len(raw) > 2 && raw[0] == '/' && raw[2] == ':' {
			raw = raw[1:]
		}
		if !filepath.IsAbs(raw) {
			return "", false
		}
	}
	if raw == "" || raw != strings.TrimSpace(raw) || strings.HasPrefix(raw, "~") || strings.Contains(raw, "://") || strings.HasPrefix(raw, "file:") || strings.ContainsRune(raw, 0) || !utf8.ValidString(raw) {
		return "", false
	}
	slash := filepath.ToSlash(raw)
	if strings.HasPrefix(slash, "//") || strings.Contains("/"+slash+"/", "/../") {
		return "", false
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw), true
	}
	if base == "" || filepath.VolumeName(raw) != "" || strings.HasPrefix(slash, "/") {
		return "", false
	}
	return filepath.Join(base, raw), true
}

func (admit AdmitPath) Allows(cwd, tool, args, commandDir string) bool {
	session, ok := absolute("", cwd)
	if !ok {
		return false
	}
	read := contexttelemetry.IsFileReadTool(tool)
	search := false
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "grep", "glob", "ls":
		search = true
	}
	var fields map[string]json.RawMessage
	if args != "" {
		raw := []byte(args)
		if !Unambiguous(raw) || json.Unmarshal(raw, &fields) != nil || fields == nil {
			return false
		}
	}
	dir := ""
	checkDir := func(v string) bool {
		target, ok := absolute(session, v)
		if !ok || dir != "" && dir != target {
			return false
		}
		dir = target
		return dir == session || admit != nil && admit(cwd, dir, true)
	}
	if commandDir != "" && !checkDir(commandDir) {
		return false
	}
	var paths []json.RawMessage
	for k, v := range fields {
		switch strings.ToLower(k) {
		case "cwd", "workdir", "work_dir", "working_directory", "workingdirectory":
			var path string
			if json.Unmarshal(v, &path) != nil || !checkDir(path) {
				return false
			}
		case "path", "file_path", "filepath", "notebook_path", "notebookpath", "file", "filename", "file_name", "absolute_path", "absolutepath", "absolute_uri", "uri", "target_file", "targetfile", "directory", "dir":
			paths = append(paths, v)
		case "paths", "filepaths", "file_paths":
			if read || search {
				var list []json.RawMessage
				if json.Unmarshal(v, &list) != nil || len(list) == 0 {
					return false
				}
				paths = append(paths, list...)
			}
		}
	}
	if !read && !search {
		return true
	}
	if dir == "" {
		dir = session
	}
	if len(paths) == 0 {
		return search
	}
	for _, raw := range paths {
		var path string
		if json.Unmarshal(raw, &path) != nil {
			return false
		}
		target, ok := absolute(dir, path)
		if !ok {
			return false
		}
		if search && target == session {
			continue
		}
		if admit == nil || !admit(cwd, target, search) {
			return false
		}
		if read {
			parent, ok := gitx.ResolveFolderFS(target)
			if !ok || !admit(cwd, parent, true) {
				return false
			}
		}
	}
	return true
}

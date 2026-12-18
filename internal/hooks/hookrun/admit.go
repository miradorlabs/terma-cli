package hookrun

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/gitx"
)

func absTarget(cwd, target string) (string, bool) {
	switch {
	case target == "" || strings.HasPrefix(target, "~"):
		return "", false
	case !filepath.IsAbs(target) && cwd == "":
		return "", false
	case !filepath.IsAbs(target):
		return cwd + string(filepath.Separator) + target, true
	}
	return target, true
}

func AdmitExistingTarget(cwd, target string, isDir bool, routes func(gitDir, origin string) bool) bool {
	abs, ok := absTarget(cwd, target)
	if !ok || !present(abs, isDir) {
		return false
	}
	if info, err := os.Stat(abs); !isDir && (err != nil || info.IsDir()) {
		return false
	}
	dir, ok := gitx.ResolveFolderFS(abs)
	if !ok {
		return false
	}
	if root, _, place := gitx.PlaceFolderFS(dir); place == gitx.InCheckout && inSubmodule(root, dir) {
		return false
	}
	return AdmitTarget(cwd, target, isDir, routes)
}

func inSubmodule(root, dir string) bool {
	data, err := os.ReadFile(filepath.Join(root, ".gitmodules"))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return true
	}
	rel = filepath.ToSlash(rel)
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), "=")
		if !found || strings.TrimSpace(key) != "path" {
			continue
		}
		path := strings.Trim(strings.TrimSpace(value), "/")
		if path != "" && (rel == path || strings.HasPrefix(rel, path+"/")) {
			return true
		}
	}
	return false
}

func AdmitTarget(cwd, target string, isDir bool, routes func(gitDir, origin string) bool) bool {
	target, ok := absTarget(cwd, target)
	if !ok {
		return false
	}
	dir, ok := gitx.ResolveFolderFS(target)
	if !ok {
		return false
	}
	switch _, gitDir, place := gitx.PlaceFolderFS(dir); place {
	case gitx.NoCheckout:
		return present(target, isDir) && (!isDir || routes("", ""))
	case gitx.InCheckout:
		origin, _ := gitx.OriginFS(gitDir)
		return routes(gitDir, origin)
	}
	return false
}

func present(target string, isDir bool) bool {
	if isDir {
		_, err := os.Stat(target)
		return err == nil
	}
	info, err := os.Stat(filepath.Dir(target))
	return err == nil && info.IsDir()
}

func (r *Repo) AdmittedEdit(cwd, path string) string {
	abs, ok := absTarget(cwd, path)
	if !ok || strings.Contains("/"+filepath.ToSlash(path)+"/", "/../") {
		return ""
	}
	parent, name := filepath.Split(abs)
	dir, err := filepath.EvalSymlinks(parent)
	if err != nil || name == "" || name == "." {
		return ""
	}
	file := filepath.Join(dir, name)
	rel := EditedPath(r.Root, file)
	if rel == "" || !AdmitExistingTarget(cwd, dir, true, func(gitDir, origin string) bool {
		return gitDir == r.GitDir && origin == r.Repository.Origin
	}) {
		return ""
	}
	if info, err := os.Lstat(file); !os.IsNotExist(err) && (err != nil || !info.Mode().IsRegular()) {
		return ""
	}
	return rel
}

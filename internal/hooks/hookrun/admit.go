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
	return ok && present(abs, isDir) && AdmitTarget(cwd, target, isDir, routes)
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

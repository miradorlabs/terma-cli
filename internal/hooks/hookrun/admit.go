package hookrun

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/gitx"
)

func AdmitTarget(cwd, target string, isDir bool, routes func(gitDir, origin string) bool) bool {
	switch {
	case target == "" || strings.HasPrefix(target, "~"):
		return false
	case !filepath.IsAbs(target) && cwd == "":
		return false
	case !filepath.IsAbs(target):
		target = cwd + string(filepath.Separator) + target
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
	if !isDir {
		target = filepath.Dir(target)
	}
	info, err := os.Stat(target)
	return err == nil && info.IsDir()
}

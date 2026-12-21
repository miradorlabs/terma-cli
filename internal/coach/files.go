package coach

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var docExtensions = map[string]bool{
	".md": true, ".mdx": true, ".markdown": true, ".txt": true, ".text": true, ".rst": true, ".adoc": true, ".asciidoc": true,
	".org": true, ".rtf": true, ".pdf": true, ".csv": true, ".log": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".svg": true, ".ico": true,
}

var docNames = map[string]bool{
	"license": true, "licence": true, "notice": true, "authors": true, "contributors": true, "changelog": true, "codeowners": true, "readme": true,
}

func CodeFile(path string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(path)))
	if base == "" || base == "." || base == "/" {
		return true
	}
	if docNames[base] {
		return false
	}
	return !docExtensions[filepath.Ext(base)]
}

func codeEdit(c Call) bool {
	files := c.Files
	if len(files) == 0 && c.Shape != "" {
		files = []string{c.Shape}
	}
	if len(files) == 0 {
		return true
	}
	return slices.ContainsFunc(files, CodeFile)
}

const maxDigestSize = 4 << 20

func (c *Call) EditedFile(path, cwd string) {
	if !filepath.IsAbs(path) && cwd != "" {
		path = filepath.Join(cwd, path)
	}
	c.Shape, c.Result = path, FileDigest(path)
}

func FileDigest(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxDigestSize {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:12])
}

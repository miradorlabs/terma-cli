package boundary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var commentDirectives = []string{"//go:", "//nolint:"}

var commentlessSkips = []string{".git", "bin", "node_modules", "testdata", "vendor"}

func TestNoComments(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && slices.Contains(commentlessSkips, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return err
		}
		if ast.IsGenerated(f) {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		for _, group := range f.Comments {
			for _, c := range group.List {
				if !slices.ContainsFunc(commentDirectives, func(d string) bool { return strings.HasPrefix(c.Text, d) }) {
					t.Errorf("%s:%d: a comment. Delete it: name the code so it needs none, and put the why in the PR description (AGENTS.md: Comments). Only //go: and //nolint: directives are allowed.", filepath.ToSlash(rel), fset.Position(c.Pos()).Line)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

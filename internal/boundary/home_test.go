package boundary

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"testing"
)

func TestAMovedHomeMovesOnWindowsToo(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	windows := build.Default
	windows.GOOS = "windows"
	for _, p := range listPackages(t) {
		for _, name := range slices.Concat(p.TestGoFiles, p.XTestGoFiles) {
			runs, err := windows.MatchFile(p.Dir, name)
			if err != nil {
				t.Fatal(err)
			}
			if !runs {
				continue
			}
			fset := token.NewFileSet()
			path := filepath.Join(p.Dir, name)
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			rel, _ := filepath.Rel(root, path)
			ast.Inspect(f, func(n ast.Node) bool {
				block, ok := n.(*ast.BlockStmt)
				if !ok {
					return true
				}
				profiles := setenvs(block, "USERPROFILE")
				for home, pos := range setenvs(block, "HOME") {
					if _, ok := profiles[home]; !ok {
						t.Errorf("%s:%d: HOME moves to %s and USERPROFILE does not: os.UserHomeDir reads USERPROFILE on Windows, where this test would use the developer's own home. Set both to the same value", filepath.ToSlash(rel), fset.Position(pos).Line, home)
					}
				}
				return true
			})
		}
	}
}

func setenvs(block *ast.BlockStmt, name string) map[string]token.Pos {
	values := map[string]token.Pos{}
	for _, s := range block.List {
		stmt, ok := s.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := stmt.X.(*ast.CallExpr)
		if !ok || len(call.Args) != 2 || types.ExprString(call.Args[0]) != `"`+name+`"` {
			continue
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Setenv" {
			continue
		}
		if _, literal := call.Args[1].(*ast.BasicLit); !literal {
			values[types.ExprString(call.Args[1])] = call.Pos()
		}
	}
	return values
}

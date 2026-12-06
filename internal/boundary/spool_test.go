package boundary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestAgentsNeverAppendToSpoolDirectly(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	fset := token.NewFileSet()
	err := filepath.WalkDir(filepath.Join(root, "internal", "agents"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if slices.Contains(commentlessSkips, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		spoolPkg := importAlias(f, module+"/internal/spool")
		checkNoDirectSpoolAppend(t, fset, rel, f, spoolPkg)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func importAlias(f *ast.File, target string) string {
	for _, imp := range f.Imports {
		v, err := strconv.Unquote(imp.Path.Value)
		if err != nil || v != target {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name == "_" || imp.Name.Name == "." {
				return ""
			}
			return imp.Name.Name
		}
		return filepath.Base(target)
	}
	return ""
}

func checkNoDirectSpoolAppend(t *testing.T, fset *token.FileSet, rel string, f *ast.File, spoolPkg string) {
	t.Helper()
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		spoolVars := map[string]bool{}
		collectSpoolParams(fn.Recv, spoolPkg, spoolVars)
		collectSpoolParams(fn.Type.Params, spoolPkg, spoolVars)
		collectSpoolParams(fn.Type.Results, spoolPkg, spoolVars)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncLit:
				collectSpoolParams(x.Type.Params, spoolPkg, spoolVars)
				collectSpoolParams(x.Type.Results, spoolPkg, spoolVars)
			case *ast.ValueSpec:
				if isSpoolType(x.Type, spoolPkg) {
					for _, id := range x.Names {
						spoolVars[id.Name] = true
					}
				}
				for i, id := range x.Names {
					if i < len(x.Values) && isSpoolExpr(x.Values[i], spoolPkg, spoolVars) {
						spoolVars[id.Name] = true
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || id.Name == "_" {
						continue
					}
					if i < len(x.Rhs) && isSpoolExpr(x.Rhs[i], spoolPkg, spoolVars) {
						spoolVars[id.Name] = true
					}
				}
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && spoolPkg != "" {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == spoolPkg && sel.Sel.Name == "Open" {
						line := fset.Position(x.Pos()).Line
						t.Errorf("%s:%d opens a spool directly (%s.Open): agents emit through hookrun.Env.EmitFor, hookrun.Env.AppendFor, or hookrun.Turns.AppendFor", rel, line, spoolPkg)
					}
				}
			case *ast.SelectorExpr:
				switch x.Sel.Name {
				case "Append", "AppendContext", "AppendAsCollected":
					if isSpoolExpr(x.X, spoolPkg, spoolVars) {
						line := fset.Position(x.Pos()).Line
						t.Errorf("%s:%d appends to the spool directly (.%s): use hookrun.Env.EmitFor, hookrun.Env.AppendFor, or hookrun.Turns.AppendFor so the event is routed and stamped", rel, line, x.Sel.Name)
					}
				}
			}
			return true
		})
	}
}

func collectSpoolParams(fl *ast.FieldList, spoolPkg string, dst map[string]bool) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		if isSpoolType(field.Type, spoolPkg) {
			for _, id := range field.Names {
				dst[id.Name] = true
			}
		}
	}
}

func isSpoolType(expr ast.Expr, spoolPkg string) bool {
	if expr == nil || spoolPkg == "" {
		return false
	}
	for {
		star, ok := expr.(*ast.StarExpr)
		if !ok {
			break
		}
		expr = star.X
	}
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Spool" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == spoolPkg
}

func isSpoolExpr(expr ast.Expr, spoolPkg string, spoolVars map[string]bool) bool {
	for {
		switch x := expr.(type) {
		case *ast.ParenExpr:
			expr = x.X
		case *ast.Ident:
			return spoolVars[x.Name]
		case *ast.SelectorExpr:
			return x.Sel.Name == "Spool"
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && spoolPkg != "" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == spoolPkg && sel.Sel.Name == "Open" {
					return true
				}
			}
			return false
		default:
			return false
		}
	}
}

package boundary

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestTestsSettingHomeAlsoSetUserProfile(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	winBuild := build.Default
	winBuild.GOOS = "windows"
	winBuild.GOARCH = "amd64"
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
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		ok, err := winBuild.MatchFile(filepath.Dir(path), filepath.Base(path))
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkHomeScope(t, fset, rel, fn.Body, false)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type nestedScope struct {
	body         *ast.BlockStmt
	skipsWindows bool
}

type envSite struct {
	line int
	val  string
}

func checkHomeScope(t *testing.T, fset *token.FileSet, rel string, body *ast.BlockStmt, skipsWindows bool) {
	t.Helper()
	var homeSites []envSite
	userProfileVals := map[string]int{}
	var nested []nestedScope
	skipHere := skipsWindows

	for _, stmt := range body.List {
		if ifStmt, ok := stmt.(*ast.IfStmt); ok && skipsWindowsGuard(ifStmt) {
			skipHere = true
			continue
		}
		ast.Inspect(stmt, func(n ast.Node) bool {
			if n == nil {
				return false
			}
			switch x := n.(type) {
			case *ast.FuncLit:
				if x.Body != nil {
					nested = append(nested, nestedScope{body: x.Body, skipsWindows: skipHere})
				}
				return false
			case *ast.RangeStmt:
				if !skipHere {
					collectRangeSetenv(fset, x, &homeSites, userProfileVals)
				}
			case *ast.CallExpr:
				if skipHere {
					return true
				}
				key, val, ok := setenvLiteral(x)
				if !ok {
					return true
				}
				switch key {
				case "HOME":
					homeSites = append(homeSites, envSite{line: fset.Position(x.Pos()).Line, val: val})
				case "USERPROFILE":
					userProfileVals[val]++
				}
			}
			return true
		})
	}

	for _, site := range homeSites {
		if strings.Contains(site.val, ".TempDir()") {
			t.Errorf("%s:%d sets HOME to %s directly: assign TempDir to a variable and pass it to both HOME and USERPROFILE so Windows and Unix share one home", rel, site.line, site.val)
			continue
		}
		if userProfileVals[site.val] > 0 {
			userProfileVals[site.val]--
			continue
		}
		t.Errorf("%s:%d sets HOME to %s without a matching USERPROFILE: os.UserHomeDir reads USERPROFILE on Windows; set USERPROFILE to the same value alongside HOME", rel, site.line, site.val)
	}
	for _, sub := range nested {
		checkHomeScope(t, fset, rel, sub.body, sub.skipsWindows)
	}
}

func collectRangeSetenv(fset *token.FileSet, rng *ast.RangeStmt, homeSites *[]envSite, userProfileVals map[string]int) {
	lit, ok := rng.X.(*ast.CompositeLit)
	if !ok || len(lit.Elts) == 0 {
		return
	}
	keyVar := identName(rng.Key)
	valVar := identName(rng.Value)
	_, isMap := lit.Elts[0].(*ast.KeyValueExpr)
	targetKeyVar := valVar
	if isMap {
		targetKeyVar = keyVar
	}
	if targetKeyVar == "" {
		return
	}
	valArg, ok := rangeSetenvValForKey(rng.Body, targetKeyVar)
	if !ok {
		return
	}
	for _, elt := range lit.Elts {
		switch e := elt.(type) {
		case *ast.KeyValueExpr:
			key, ok := stringLit(e.Key)
			if !ok {
				continue
			}
			val := valArg
			if valVar != "" && valArg == valVar {
				val = types.ExprString(e.Value)
			}
			switch key {
			case "HOME":
				*homeSites = append(*homeSites, envSite{line: fset.Position(e.Pos()).Line, val: val})
			case "USERPROFILE":
				userProfileVals[val]++
			}
		case *ast.BasicLit:
			key, ok := stringLit(e)
			if !ok {
				continue
			}
			switch key {
			case "HOME":
				*homeSites = append(*homeSites, envSite{line: fset.Position(e.Pos()).Line, val: valArg})
			case "USERPROFILE":
				userProfileVals[valArg]++
			}
		}
	}
}

func rangeSetenvValForKey(body *ast.BlockStmt, keyVar string) (valArg string, ok bool) {
	ast.Inspect(body, func(n ast.Node) bool {
		if ok {
			return false
		}
		if _, isLit := n.(*ast.FuncLit); isLit {
			return false
		}
		call, isCall := n.(*ast.CallExpr)
		if !isCall || len(call.Args) < 2 {
			return true
		}
		sel, isSel := call.Fun.(*ast.SelectorExpr)
		if !isSel || sel.Sel.Name != "Setenv" {
			return true
		}
		if types.ExprString(call.Args[0]) != keyVar {
			return true
		}
		valArg = types.ExprString(call.Args[1])
		ok = true
		return false
	})
	return valArg, ok
}

func identName(expr ast.Expr) string {
	id, ok := expr.(*ast.Ident)
	if !ok || id.Name == "_" {
		return ""
	}
	return id.Name
}

func setenvLiteral(call *ast.CallExpr) (key, val string, ok bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Setenv" || len(call.Args) < 2 {
		return "", "", false
	}
	key, ok = stringLit(call.Args[0])
	if !ok {
		return "", "", false
	}
	return key, types.ExprString(call.Args[1]), true
}

func stringLit(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

func skipsWindowsGuard(stmt *ast.IfStmt) bool {
	if stmt.Else != nil {
		return false
	}
	bin, ok := stmt.Cond.(*ast.BinaryExpr)
	if !ok || bin.Op != token.EQL {
		return false
	}
	isWin := (isRuntimeGOOS(bin.X) && isStringLit(bin.Y, "windows")) || (isStringLit(bin.X, "windows") && isRuntimeGOOS(bin.Y))
	if !isWin {
		return false
	}
	for _, s := range stmt.Body.List {
		if _, ok := s.(*ast.ReturnStmt); ok {
			return true
		}
		exprStmt, ok := s.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call, ok := exprStmt.X.(*ast.CallExpr)
		if !ok {
			continue
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		switch sel.Sel.Name {
		case "Skip", "Skipf", "SkipNow":
			return true
		}
	}
	return false
}

func isRuntimeGOOS(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "GOOS" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "runtime"
}

func isStringLit(expr ast.Expr, want string) bool {
	s, ok := stringLit(expr)
	return ok && s == want
}

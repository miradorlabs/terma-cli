package boundary

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var notTerma = map[string]string{
	"internal/relay/daemon": "asks this machine's own relay over loopback",
	"internal/selfupdate":   "follows GitHub's redirects to the hosts it allows, and installs only what a release key signed",
	"internal/skillinstall": "follows GitHub's redirects over https, and unpacks only an archive",
}

var redirectFollowers = []string{"DefaultClient", "Get", "Head", "Post", "PostForm"}

var pageChecks = []string{"IsWebPage", "looksLikeWebPage", "WebPage"}

func TestRequestsToTermaExpectAnotherServerToAnswer(t *testing.T) {
	t.Parallel()
	exports := exportData(t)
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })
	unused := maps.Clone(notTerma)
	for _, p := range listPackages(t) {
		if !slices.Contains(p.Imports, "net/http") || !within(p.ImportPath, "cmd") && !within(p.ImportPath, "internal") {
			continue
		}
		rel := strings.TrimPrefix(p.ImportPath, module+"/")
		if _, ok := notTerma[rel]; ok {
			delete(unused, rel)
			continue
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}}
		if _, err := (&types.Config{Importer: imports}).Check(p.ImportPath, fset, files, info); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			for _, d := range f.Decls {
				followed, statuses, checksPage := httpUses(info, d)
				for _, pos := range followed {
					t.Errorf("%s: this client follows redirects, so a sign-in page can take the request, its token and the answer: use an http.Client literal that sets CheckRedirect", fset.Position(pos))
				}
				if len(statuses) > 0 && !checksPage {
					t.Errorf("%s: a status is read with no web page check beside it: a captive portal or proxy answers with any status, 200 included, so ask sendas.IsWebPage before trusting it", fset.Position(statuses[0]))
				}
			}
		}
	}
	for rel := range unused {
		t.Errorf("%s no longer uses net/http: take it off notTerma", rel)
	}
}

func httpUses(info *types.Info, d ast.Decl) (followed, statuses []token.Pos, checksPage bool) {
	ast.Inspect(d, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if types.TypeString(info.TypeOf(x), nil) == "net/http.Client" && !slices.ContainsFunc(x.Elts, func(e ast.Expr) bool {
				kv, ok := e.(*ast.KeyValueExpr)
				return ok && types.ExprString(kv.Key) == "CheckRedirect"
			}) {
				followed = append(followed, x.Pos())
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == "StatusCode" && strings.TrimPrefix(types.TypeString(info.TypeOf(x.X), nil), "*") == "net/http.Response" {
				statuses = append(statuses, x.Pos())
			}
		case *ast.Ident:
			o := info.Uses[x]
			if o != nil && o.Pkg() != nil && o.Pkg().Path() == "net/http" && o.Parent() == o.Pkg().Scope() && slices.Contains(redirectFollowers, o.Name()) {
				followed = append(followed, x.Pos())
			}
			checksPage = checksPage || slices.Contains(pageChecks, x.Name)
		}
		return true
	})
	return followed, statuses, checksPage
}

func exportData(t *testing.T) map[string]string {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export", "./cmd/...", "./internal/...")
	cmd.Dir = repoRoot(t)
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			t.Fatalf("go list -export: %v\n%s", err, exit.Stderr)
		}
		t.Fatal(err)
	}
	files := map[string]string{}
	for dec := json.NewDecoder(strings.NewReader(string(out))); dec.More(); {
		var p struct{ ImportPath, Export string }
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		files[p.ImportPath] = p.Export
	}
	return files
}

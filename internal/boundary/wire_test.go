package boundary

import (
	"encoding/json"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	termaagents "github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/hooks/dispatch"
)

var updateWire = flag.Bool("update-wire", false, "add newly shipped wire names to testdata/frozen_wire_names.json")

type frozenWireNames struct {
	Trailers     []string `json:"trailers"`
	HookEvents   []string `json:"hook_events"`
	SemconvKeys  []string `json:"semconv_keys"`
	SemconvEvent []string `json:"semconv_events"`
}

func currentWireNames(t *testing.T) frozenWireNames {
	t.Helper()
	reg := builtin.Agents("")
	hooks := map[string]bool{}
	for _, name := range dispatch.GitHookEvents() {
		hooks[name] = true
	}
	for name := range reg.Handlers() {
		hooks[name] = true
	}
	for _, r := range reg.With[termaagents.Renderer]() {
		for name := range r.Renders() {
			hooks[name] = true
		}
	}
	trailers := parseTrailerConstants(t)
	keys, events := parseSemconvConstants(t)
	return frozenWireNames{
		Trailers:     slices.Sorted(maps.Keys(trailers)),
		HookEvents:   slices.Sorted(maps.Keys(hooks)),
		SemconvKeys:  slices.Sorted(maps.Keys(keys)),
		SemconvEvent: slices.Sorted(maps.Keys(events)),
	}
}

func parseTrailerConstants(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join(repoRoot(t), "internal", "trailer")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	trailers := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					name := ident.Name
					if !strings.HasPrefix(name, "Key") {
						continue
					}
					if i >= len(vs.Values) {
						t.Errorf("internal/trailer/%s: %s must have a string literal value", e.Name(), name)
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Errorf("internal/trailer/%s: %s must be a plain string literal", e.Name(), name)
						continue
					}
					val, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Errorf("internal/trailer/%s: unquote %s: %v", e.Name(), name, err)
						continue
					}
					trailers[val] = name
				}
			}
		}
	}
	return trailers
}

func parseSemconvConstants(t *testing.T) (keys, events map[string]string) {
	t.Helper()
	path := filepath.Join(repoRoot(t), "internal", "semconv", "semconv.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	keys, events = map[string]string{}, map[string]string{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 {
				continue
			}
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				continue
			}
			name := vs.Names[0].Name
			switch {
			case strings.HasSuffix(name, "Key"):
				keys[val] = name
			case strings.HasSuffix(name, "Event"):
				events[val] = name
			}
		}
	}
	return keys, events
}

func TestFrozenWireNamesNeverRenamedOrRemoved(t *testing.T) {
	t.Parallel()
	cur := currentWireNames(t)
	path := filepath.Join(repoRoot(t), "internal", "boundary", "testdata", "frozen_wire_names.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var frozen frozenWireNames
	if err := json.Unmarshal(raw, &frozen); err != nil {
		t.Fatal(err)
	}
	removed := false
	checkFrozen := func(kind string, want, got []string) {
		for _, w := range want {
			if !slices.Contains(got, w) {
				removed = true
				t.Errorf("frozen %s %q was renamed or removed: wire names are frozen across repos (additive only)", kind, w)
			}
		}
	}
	checkFrozen("commit trailer", frozen.Trailers, cur.Trailers)
	checkFrozen("hook event", frozen.HookEvents, cur.HookEvents)
	checkFrozen("semconv key", frozen.SemconvKeys, cur.SemconvKeys)
	checkFrozen("semconv event", frozen.SemconvEvent, cur.SemconvEvent)
	if removed {
		return
	}
	if *updateWire {
		data, err := json.MarshalIndent(cur, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	checkUnrecorded := func(kind string, want, got []string) {
		for _, g := range got {
			if !slices.Contains(want, g) {
				t.Errorf("new %s %q is not recorded in %s; run `go test ./internal/boundary -run TestFrozenWireNamesNeverRenamedOrRemoved -update-wire`", kind, g, path)
			}
		}
	}
	checkUnrecorded("commit trailer", frozen.Trailers, cur.Trailers)
	checkUnrecorded("hook event", frozen.HookEvents, cur.HookEvents)
	checkUnrecorded("semconv key", frozen.SemconvKeys, cur.SemconvKeys)
	checkUnrecorded("semconv event", frozen.SemconvEvent, cur.SemconvEvent)
}

func gitConfigKey(parent ast.Node, lit *ast.BasicLit) bool {
	args, ok := parent.(*ast.CompositeLit)
	if !ok || len(args.Elts) != 3 || args.Elts[1] != lit {
		return false
	}
	cmd, ok := args.Elts[0].(*ast.BasicLit)
	return ok && cmd.Value == `"config"`
}

func TestNoHardcodedSemconvOrTrailerLiterals(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	trailers := parseTrailerConstants(t)
	keys, events := parseSemconvConstants(t)
	known := map[string]string{}
	for v, c := range trailers {
		known[v] = "trailer." + c
	}
	for v, c := range keys {
		known[v] = "semconv." + c
	}
	for v, c := range events {
		known[v] = "semconv." + c
	}
	fset := token.NewFileSet()
	for _, p := range listPackages(t) {
		if !within(p.ImportPath, "cmd") && !within(p.ImportPath, "internal") {
			continue
		}
		if p.ImportPath == module+"/internal/semconv" || p.ImportPath == module+"/internal/trailer" {
			continue
		}
		for _, name := range p.GoFiles {
			path := filepath.Join(p.Dir, name)
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool {
				switch x := n.(type) {
				case *ast.ImportSpec:
					return false
				case *ast.BasicLit:
					if x.Kind != token.STRING {
						return true
					}
					s, err := strconv.Unquote(x.Value)
					if err != nil {
						return true
					}
					if s == "user.email" && rel == "internal/hooks/hookruntest/hookruntest.go" && gitConfigKey(stack[len(stack)-1], x) {
						return true
					}
					if c, found := known[s]; found {
						t.Errorf("%s:%d uses raw literal %q instead of %s", rel, fset.Position(x.Pos()).Line, s, c)
					}
				}
				return true
			})
		}
	}
}

func TestSemconvRegistryMatchesGeneratedGo(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	var attrsDoc struct {
		Attributes []struct {
			Key string `yaml:"key"`
		} `yaml:"attributes"`
	}
	rawAttrs, err := os.ReadFile(filepath.Join(root, "semconv", "registry", "attributes.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(rawAttrs, &attrsDoc); err != nil {
		t.Fatalf("parse attributes.yaml: %v", err)
	}
	var eventsDoc struct {
		Events []struct {
			Name string `yaml:"name"`
		} `yaml:"events"`
	}
	rawEvents, err := os.ReadFile(filepath.Join(root, "semconv", "registry", "events.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(rawEvents, &eventsDoc); err != nil {
		t.Fatalf("parse events.yaml: %v", err)
	}
	keys, events := parseSemconvConstants(t)
	yamlKeys := map[string]bool{}
	for _, a := range attrsDoc.Attributes {
		yamlKeys[a.Key] = true
		if _, ok := keys[a.Key]; !ok {
			t.Errorf("semconv/registry/attributes.yaml declares %q, missing from internal/semconv/semconv.go (run make semconv)", a.Key)
		}
	}
	for k := range keys {
		if (strings.HasPrefix(k, "terma.") || strings.HasPrefix(k, "mirador.")) && !yamlKeys[k] {
			t.Errorf("internal/semconv/semconv.go declares %q, missing from semconv/registry/attributes.yaml (never edit semconv.go by hand)", k)
		}
	}
	yamlEvents := map[string]bool{}
	for _, ev := range eventsDoc.Events {
		yamlEvents[ev.Name] = true
		if _, ok := events[ev.Name]; !ok {
			t.Errorf("semconv/registry/events.yaml declares %q, missing from internal/semconv/semconv.go (run make semconv)", ev.Name)
		}
	}
	for ev := range events {
		if !yamlEvents[ev] {
			t.Errorf("internal/semconv/semconv.go declares event %q, missing from semconv/registry/events.yaml (never edit semconv.go by hand)", ev)
		}
	}
}

var shellRCAllowedImporters = map[string]bool{
	module + "/internal/agents/copilot": true,
	module + "/internal/cli":            true,
	module + "/internal/doctor":         true,
}

func declarativeShellTarget(rel, value string, stack []ast.Node) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch n := stack[i].(type) {
		case *ast.CompositeLit:
			continue
		case *ast.ValueSpec:
			if len(n.Names) != 1 {
				return false
			}
			name := n.Names[0].Name
			return rel == "internal/agents/declarative.go" && name == "bashLoginFiles" ||
				rel == "internal/agents/copilot/declarative.go" && name == "launcherFiles"
		case *ast.BinaryExpr:
			id, ok := n.X.(*ast.Ident)
			return rel == "internal/agents/declarative.go" && n.Op == token.EQL && ok && id.Name == "target" && value == ".bashrc"
		default:
			return false
		}
	}
	return false
}

var shellRCFiles = []string{".zshrc", ".bashrc", ".bash_profile", ".bash_login", "config.fish", "conf.d/terma.fish"}

func TestOnlyShellRCTouchesShellStartupFiles(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	fset := token.NewFileSet()
	for _, p := range listPackages(t) {
		if !within(p.ImportPath, "cmd") && !within(p.ImportPath, "internal") {
			continue
		}
		if p.ImportPath == module+"/internal/shellrc" {
			continue
		}
		if slices.Contains(p.Imports, module+"/internal/shellrc") && !shellRCAllowedImporters[p.ImportPath] {
			t.Errorf("%s imports internal/shellrc: only terma launch and its copilot/doctor plumbing touch user shell startup files", p.ImportPath)
		}
		for _, name := range p.GoFiles {
			path := filepath.Join(p.Dir, name)
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.PreorderStack(f, nil, func(n ast.Node, stack []ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				for _, rc := range shellRCFiles {
					if strings.Contains(s, rc) && !declarativeShellTarget(rel, s, stack) {
						t.Errorf("%s:%d references shell startup file %q outside internal/shellrc", rel, fset.Position(lit.Pos()).Line, rc)
					}
				}
				return true
			})
		}
	}
}

func TestRepohooksNeverExportsRemove(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(repoRoot(t), "internal", "repohooks")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() {
				continue
			}
			lower := strings.ToLower(fn.Name.Name)
			if strings.Contains(lower, "remove") || strings.Contains(lower, "uninstall") || strings.Contains(lower, "delete") {
				t.Errorf("internal/repohooks/%s exports %s: git hooks are never removed once installed", e.Name(), fn.Name.Name)
			}
		}
	}
}

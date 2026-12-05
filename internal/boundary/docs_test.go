package boundary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var docPath = regexp.MustCompile(`(?:^|[^\w/.-])((?:internal|cmd|docs|scripts|test|npm)/[\w./-]*[\w/])`)

var goSymbol = regexp.MustCompile(`^(.*)\.[A-Z]\w*$`)

func TestDocsNamePathsThatExist(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	docs := []string{"README.md", "AGENTS.md"}
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".md") {
			rel, _ := filepath.Rel(root, path)
			docs = append(docs, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range docs {
		data, err := os.ReadFile(filepath.Join(root, doc))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, m := range docPath.FindAllStringSubmatch(line, -1) {
				path := strings.TrimRight(m[1], "./")
				if strings.Contains(path, "/bin/") || strings.HasSuffix(path, "/bin") {
					continue
				}
				if exists(root, path) {
					continue
				}
				if s := goSymbol.FindStringSubmatch(path); s != nil && exists(root, s[1]) {
					continue
				}
				t.Errorf("%s:%d names %s, which does not exist", doc, i+1, path)
			}
		}
	}
}

func exists(root, path string) bool {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
	return err == nil
}

var docSymbol = regexp.MustCompile("`([a-z][a-z0-9]*)\\.([A-Z]\\w*)(?:\\.(\\w+))?")

func TestDocsNameSymbolsThatExist(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	declared := map[string]map[string]bool{}
	for _, p := range listPackages(t) {
		name := filepath.Base(p.ImportPath)
		if declared[name] == nil {
			declared[name] = map[string]bool{}
		}
		for _, f := range slices.Concat(p.GoFiles, p.TestGoFiles) {
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, f), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range file.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					declared[name][d.Name.Name] = true
				case *ast.GenDecl:
					for _, s := range d.Specs {
						switch s := s.(type) {
						case *ast.TypeSpec:
							declared[name][s.Name.Name] = true
						case *ast.ValueSpec:
							for _, n := range s.Names {
								declared[name][n.Name] = true
							}
						}
					}
				}
			}
		}
	}
	docs := []string{"README.md", "AGENTS.md"}
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".md") {
			rel, _ := filepath.Rel(root, path)
			docs = append(docs, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range docs {
		data, err := os.ReadFile(filepath.Join(root, doc))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, m := range docSymbol.FindAllStringSubmatch(line, -1) {
				syms, ours := declared[m[1]]
				if !ours || syms[m[2]] {
					continue
				}
				t.Errorf("%s:%d names %s.%s, which package %s does not declare", doc, i+1, m[1], m[2], m[1])
			}
		}
	}
}

const maxAgentsDocBytes = 512

func TestAgentsDocStaysSmallAndRootOnly(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	skipDirs := []string{".git", "bin", "node_modules", "testdata", "vendor"}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && slices.Contains(skipDirs, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if isBannedAgentProse(rel, d.Name()) {
			t.Errorf("%s: unverified agent prose is not allowed; enforce rules in tests, types, or lints", rel)
			return nil
		}
		upper := strings.ToUpper(d.Name())
		if upper != "AGENTS.MD" && upper != "CLAUDE.MD" {
			return nil
		}
		if rel != "AGENTS.md" {
			t.Errorf("%s: only root AGENTS.md is allowed; keep rules in root AGENTS.md or enforce them in tests", rel)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxAgentsDocBytes {
			t.Errorf("AGENTS.md is %d bytes (limit %d): cut code narration and enforce mechanical rules in tests", info.Size(), maxAgentsDocBytes)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func isBannedAgentProse(rel, name string) bool {
	if name == ".cursorrules" || strings.HasPrefix(rel, ".cursor/rules/") || rel == ".github/copilot-instructions.md" || strings.HasPrefix(rel, ".agents/") {
		return true
	}
	if strings.HasSuffix(rel, ".md") {
		if strings.HasPrefix(rel, ".claude/skills/") || strings.HasPrefix(rel, "docs/plans/") || strings.HasPrefix(rel, "tests/formal/") {
			return true
		}
	}
	return false
}

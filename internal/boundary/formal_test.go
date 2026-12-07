package boundary

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type formalAreasSpec struct {
	TLAAreas []struct {
		Name  string   `json:"name"`
		Files []string `json:"files"`
		Views []string `json:"views"`
	} `json:"tla_areas"`
	PropertyChecks []struct {
		Package string   `json:"package"`
		Files   []string `json:"files"`
	} `json:"property_checks"`
}

func TestFormalAreasRegistryMatchesTree(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	formalDir := filepath.Join(root, "tests", "formal")
	raw, err := os.ReadFile(filepath.Join(formalDir, "areas.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec formalAreasSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse tests/formal/areas.json: %v", err)
	}
	entries, err := os.ReadDir(formalDir)
	if err != nil {
		t.Fatal(err)
	}
	var diskAreas []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(formalDir, e.Name(), "run.sh")); err == nil {
			diskAreas = append(diskAreas, e.Name())
		}
	}
	slices.Sort(diskAreas)

	var specAreas []string
	for _, a := range spec.TLAAreas {
		specAreas = append(specAreas, a.Name)
		areaDir := filepath.Join(formalDir, a.Name)
		if _, err := os.Stat(filepath.Join(areaDir, "run.sh")); err != nil {
			t.Errorf("tests/formal/areas.json lists unknown area %q", a.Name)
			continue
		}
		for _, pat := range a.Files {
			matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat)))
			if err != nil || len(matches) == 0 {
				t.Errorf("tests/formal/areas.json (%s): pattern %q matches no files", a.Name, pat)
			}
		}
		for _, view := range a.Views {
			if _, err := os.Stat(filepath.Join(areaDir, view)); err != nil {
				t.Errorf("tests/formal/areas.json (%s): missing visualizer %s", a.Name, view)
			}
		}
		checkFormalTSVConfigs(t, areaDir, a.Name)
	}
	slices.Sort(specAreas)
	if !slices.Equal(diskAreas, specAreas) {
		t.Errorf("tests/formal/areas.json areas = %v, disk areas = %v", specAreas, diskAreas)
	}
	checkFormalRunnerAreas(t, filepath.Join(formalDir, "run.sh"), specAreas)

	var specPropPkgs []string
	for _, p := range spec.PropertyChecks {
		specPropPkgs = append(specPropPkgs, p.Package)
		pkgDir := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(p.Package, "./")))
		propTests, err := filepath.Glob(filepath.Join(pkgDir, "*_property_test.go"))
		if err != nil || len(propTests) == 0 {
			t.Errorf("tests/formal/areas.json property check (%s): no *_property_test.go in %s", p.Package, pkgDir)
		}
		for _, pat := range p.Files {
			matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat)))
			if err != nil || len(matches) == 0 {
				t.Errorf("tests/formal/areas.json property check (%s): pattern %q matches no files", p.Package, pat)
			}
		}
	}
	slices.Sort(specPropPkgs)
	diskPropPkgs := discoverPropertyPackages(t, root)
	if !slices.Equal(diskPropPkgs, specPropPkgs) {
		t.Errorf("tests/formal/areas.json property packages = %v, disk *_property_test.go packages = %v", specPropPkgs, diskPropPkgs)
	}
}

func discoverPropertyPackages(t *testing.T, root string) []string {
	t.Helper()
	found := map[string]bool{}
	for _, sub := range []string{"cmd", "internal"} {
		base := filepath.Join(root, sub)
		err := filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), "_property_test.go") {
				return nil
			}
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			found["./"+filepath.ToSlash(rel)+"/"] = true
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var pkgs []string
	for pkg := range found {
		pkgs = append(pkgs, pkg)
	}
	slices.Sort(pkgs)
	return pkgs
}

func TestFormalAffectedScript(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not installed")
	}
	script := filepath.Join(repoRoot(t), "tests", "formal", "affected.sh")
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"internal/relay/cutoff.go"}, []string{"tla:relay-fencing"}},
		{[]string{"internal/history/pacer.go"}, []string{"tla:history-upload", "tla:history-queue"}},
		{[]string{"internal/routing/route.go"}, []string{"property:./internal/routing/"}},
	}
	for _, tc := range cases {
		out, err := exec.Command(script, tc.args...).CombinedOutput()
		if err != nil {
			t.Fatalf("affected.sh %v failed: %v\n%s", tc.args, err, out)
		}
		lines := strings.Fields(string(out))
		for _, want := range tc.want {
			if !slices.Contains(lines, want) {
				t.Errorf("affected.sh %v = %v, missing %q", tc.args, lines, want)
			}
		}
	}
	if out, err := exec.Command(script, "--git", "nonexistent-revision-for-test").CombinedOutput(); err == nil {
		t.Fatalf("affected.sh --git nonexistent-revision-for-test succeeded with output %q, want error", out)
	}
	t.Run("git rename and untracked", func(t *testing.T) {
		tmp := t.TempDir()
		formalDir := filepath.Join(tmp, "tests", "formal")
		if err := os.MkdirAll(formalDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"areas.json", "affected.sh"} {
			data, err := os.ReadFile(filepath.Join(repoRoot(t), "tests", "formal", name))
			if err != nil {
				t.Fatal(err)
			}
			mode := os.FileMode(0o644)
			if name == "affected.sh" {
				mode = 0o755
			}
			if err := os.WriteFile(filepath.Join(formalDir, name), data, mode); err != nil {
				t.Fatal(err)
			}
		}
		gitEnv := make([]string, 0, len(os.Environ())+8)
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "GIT_") || strings.HasPrefix(kv, "HOME=") {
				continue
			}
			gitEnv = append(gitEnv, kv)
		}
		gitEnv = append(gitEnv,
			"HOME="+tmp,
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=test",
			"GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=test",
			"GIT_COMMITTER_EMAIL=test@example.invalid",
		)
		gitRun := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = tmp
			cmd.Env = gitEnv
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		gitRun("init", "-q")
		src := filepath.Join(tmp, "internal", "relay", "cutoff.go")
		if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src, []byte("package relay\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRun("add", ".")
		gitRun("commit", "-q", "-m", "init")
		dst := filepath.Join(tmp, "internal", "spool", "flush.go")
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		gitRun("mv", "internal/relay/cutoff.go", "internal/spool/flush.go")
		untracked := filepath.Join(tmp, "internal", "session", "owner.go")
		if err := os.MkdirAll(filepath.Dir(untracked), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(untracked, []byte("package session\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(filepath.Join(formalDir, "affected.sh"), "--git", "HEAD")
		cmd.Env = gitEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("affected.sh --git HEAD failed: %v\n%s", err, out)
		}
		lines := strings.Fields(string(out))
		for _, want := range []string{"tla:relay-fencing", "tla:spool-routing", "tla:session-manifests"} {
			if !slices.Contains(lines, want) {
				t.Errorf("affected.sh --git HEAD = %v, missing %q", lines, want)
			}
		}
	})
}

var formalRunnerAreasRe = regexp.MustCompile(`(?m)^AREAS="([^"]+)"`)

func checkFormalRunnerAreas(t *testing.T, runPath string, specAreas []string) {
	t.Helper()
	data, err := os.ReadFile(runPath)
	if err != nil {
		t.Errorf("read tests/formal/run.sh: %v", err)
		return
	}
	m := formalRunnerAreasRe.FindStringSubmatch(string(data))
	if m == nil {
		t.Errorf("tests/formal/run.sh: missing AREAS assignment")
		return
	}
	runnerAreas := strings.Fields(m[1])
	slices.Sort(runnerAreas)
	if !slices.Equal(runnerAreas, specAreas) {
		t.Errorf("tests/formal/run.sh AREAS = %v, tests/formal/areas.json = %v", runnerAreas, specAreas)
	}
}

type tlaSymbols struct {
	constants map[string]bool
	operators map[string]bool
	strings   map[string]bool
}

type specRule struct {
	pattern string
	module  string
}

var (
	tlaOpDef     = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(?:\s*\([^)]*\))?\s*==`)
	tlaIdent     = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	tlaStringLit = regexp.MustCompile(`"([^"\\]+)"`)
	tlaCfgAssign = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*(?:=|<-)`)
	specCaseRe   = regexp.MustCompile(`^\s*([A-Za-z0-9_*.-]+)\)\s*echo\s+([A-Za-z0-9_]+)\s*;;`)
)

func parseSpecRules(t *testing.T, areaDir, area string) []specRule {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(areaDir, "run.sh"))
	if err != nil {
		t.Errorf("tests/formal/%s/run.sh: %v", area, err)
		return nil
	}
	inSpecOf := false
	var rules []specRule
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "spec_of()") {
			inSpecOf = true
			continue
		}
		if !inSpecOf {
			continue
		}
		if trimmed == "}" {
			break
		}
		if m := specCaseRe.FindStringSubmatch(line); m != nil && m[1] != "*" {
			rules = append(rules, specRule{pattern: m[1], module: m[2]})
		}
	}
	if len(rules) == 0 {
		t.Errorf("tests/formal/%s/run.sh: no spec_of() mappings found", area)
	}
	return rules
}

func resolveSpecModule(rules []specRule, cfg string) string {
	for _, r := range rules {
		if matched, err := filepath.Match(r.pattern, cfg); err == nil && matched {
			return r.module
		}
	}
	return ""
}

func parseTLAModuleSymbols(t *testing.T, path, area string) tlaSymbols {
	t.Helper()
	syms := tlaSymbols{
		constants: map[string]bool{},
		operators: map[string]bool{},
		strings:   map[string]bool{},
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("tests/formal/%s: read %s: %v", area, filepath.Base(path), err)
		return syms
	}
	inConstants := false
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := stripTLALineComment(rawLine)
		for _, sm := range tlaStringLit.FindAllStringSubmatch(line, -1) {
			syms.strings[sm[1]] = true
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if m := tlaOpDef.FindStringSubmatch(trimmed); m != nil {
			syms.operators[m[1]] = true
			inConstants = false
			continue
		}
		if strings.HasPrefix(trimmed, "CONSTANTS") || strings.HasPrefix(trimmed, "CONSTANT") {
			inConstants = true
			rest := strings.TrimPrefix(strings.TrimPrefix(trimmed, "CONSTANTS"), "CONSTANT")
			collectTLAConstants(rest, syms.constants)
			continue
		}
		if isTLASectionStart(trimmed) {
			inConstants = false
			continue
		}
		if inConstants {
			collectTLAConstants(trimmed, syms.constants)
		}
	}
	return syms
}

func stripTLALineComment(line string) string {
	if i := strings.Index(line, `\*`); i >= 0 {
		return line[:i]
	}
	return line
}

func collectTLAConstants(s string, dst map[string]bool) {
	for _, tok := range strings.Split(s, ",") {
		tok = strings.TrimSpace(tok)
		if m := tlaIdent.FindString(tok); m != "" {
			dst[m] = true
		}
	}
}

func isTLASectionStart(trimmed string) bool {
	for _, kw := range []string{"VARIABLES", "VARIABLE", "EXTENDS", "ASSUME", "LOCAL", "INSTANCE", "----", "===="} {
		if strings.HasPrefix(trimmed, kw) {
			return true
		}
	}
	return false
}

func checkFormalTSVConfigs(t *testing.T, areaDir, area string) {
	t.Helper()
	rules := parseSpecRules(t, areaDir, area)
	modCache := map[string]tlaSymbols{}
	symsFor := func(cfg string) (tlaSymbols, string, bool) {
		mod := resolveSpecModule(rules, cfg)
		if mod == "" {
			t.Errorf("tests/formal/%s: config %q does not match any spec_of() rule in run.sh", area, cfg)
			return tlaSymbols{}, "", false
		}
		syms, ok := modCache[mod]
		if !ok {
			syms = parseTLAModuleSymbols(t, filepath.Join(areaDir, mod+".tla"), area)
			modCache[mod] = syms
		}
		return syms, mod, true
	}

	expected := map[string]bool{}
	passCount := 0
	breakCount := 0

	for _, tsv := range []string{"expect.tsv", "breaks.tsv"} {
		data, err := os.ReadFile(filepath.Join(areaDir, tsv))
		if err != nil {
			t.Errorf("tests/formal/%s: missing %s: %v", area, tsv, err)
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Split(line, "\t")
			cfg := fields[0]
			cfgPath := filepath.Join(areaDir, "configs", cfg+".cfg")
			if _, err := os.Stat(cfgPath); err != nil {
				t.Errorf("tests/formal/%s/%s:%d references missing config configs/%s.cfg", area, tsv, i+1, cfg)
			}
			syms, mod, ok := symsFor(cfg)
			if !ok {
				continue
			}
			if tsv == "expect.tsv" {
				expected[cfg+".cfg"] = true
				if len(fields) >= 2 {
					if fields[1] == "pass" {
						passCount++
					} else if inv, ok := strings.CutPrefix(fields[1], "fail:"); ok && inv != "Deadlock" && !syms.operators[inv] {
						t.Errorf("tests/formal/%s/expect.tsv:%d names unknown TLA+ operator %q (not in %s.tla)", area, i+1, inv, mod)
					}
				}
				if len(fields) >= 3 && fields[2] != "" && !syms.operators[fields[2]] {
					t.Errorf("tests/formal/%s/expect.tsv:%d names unknown temporal property %q (not in %s.tla)", area, i+1, fields[2], mod)
				}
			} else {
				breakCount++
				if len(fields) >= 2 && !syms.strings[fields[1]] {
					t.Errorf("tests/formal/%s/breaks.tsv:%d break %q does not appear as a string literal in %s.tla", area, i+1, fields[1], mod)
				}
				if len(fields) >= 3 && fields[2] != "NoDeadlock" && !syms.operators[fields[2]] {
					t.Errorf("tests/formal/%s/breaks.tsv:%d check %q is not defined in %s.tla", area, i+1, fields[2], mod)
				}
			}
		}
	}
	if passCount == 0 {
		t.Errorf("tests/formal/%s/expect.tsv has no passing configs", area)
	}
	if breakCount == 0 {
		t.Errorf("tests/formal/%s/breaks.tsv has no vacuity breaks", area)
	}

	cfgEntries, err := os.ReadDir(filepath.Join(areaDir, "configs"))
	if err != nil {
		t.Errorf("tests/formal/%s/configs: %v", area, err)
		return
	}
	for _, e := range cfgEntries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".cfg") {
			continue
		}
		if !expected[e.Name()] {
			t.Errorf("tests/formal/%s/configs/%s is not listed in expect.tsv", area, e.Name())
		}
		cfg := strings.TrimSuffix(e.Name(), ".cfg")
		if syms, mod, ok := symsFor(cfg); ok {
			checkFormalCfgFile(t, filepath.Join(areaDir, "configs", e.Name()), area, e.Name(), mod, syms)
		}
	}
}

func checkFormalCfgFile(t *testing.T, path, area, name, mod string, syms tlaSymbols) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("tests/formal/%s/configs/%s: %v", area, name, err)
		return
	}
	section := ""
	for i, rawLine := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(stripTLALineComment(rawLine))
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		head := fields[0]
		switch head {
		case "CONSTANTS", "CONSTANT":
			section = "CONSTANTS"
			if len(fields) > 1 {
				checkCfgConstant(t, area, name, mod, i+1, strings.TrimSpace(strings.TrimPrefix(trimmed, head)), syms)
			}
			continue
		case "INVARIANTS", "INVARIANT":
			section = "CHECK"
			if len(fields) > 1 {
				checkCfgOp(t, area, name, mod, i+1, fields[1], syms)
			}
			continue
		case "PROPERTIES", "PROPERTY":
			section = "CHECK"
			if len(fields) > 1 {
				checkCfgOp(t, area, name, mod, i+1, fields[1], syms)
			}
			continue
		case "SPECIFICATION", "INIT", "NEXT", "SYMMETRY", "CONSTRAINT", "ACTION_CONSTRAINT", "VIEW", "CHECK_DEADLOCK", "ALIAS":
			section = ""
			continue
		}
		switch section {
		case "CONSTANTS":
			checkCfgConstant(t, area, name, mod, i+1, trimmed, syms)
		case "CHECK":
			checkCfgOp(t, area, name, mod, i+1, head, syms)
		}
	}
}

func checkCfgConstant(t *testing.T, area, name, mod string, line int, text string, syms tlaSymbols) {
	t.Helper()
	if m := tlaCfgAssign.FindStringSubmatch(text); m != nil && !syms.constants[m[1]] {
		t.Errorf("tests/formal/%s/configs/%s:%d assigns unknown TLA+ constant %q (not in %s.tla)", area, name, line, m[1], mod)
	}
}

func checkCfgOp(t *testing.T, area, name, mod string, line int, op string, syms tlaSymbols) {
	t.Helper()
	if !syms.operators[op] {
		t.Errorf("tests/formal/%s/configs/%s:%d checks undefined TLA+ operator %q (not in %s.tla)", area, name, line, op, mod)
	}
}

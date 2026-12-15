package boundary

import (
	"encoding/json"
	"maps"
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
	sourcePath := regexp.MustCompile(`internal/[\w/-]+\.go\b`)
	var specAreas []string
	for _, a := range spec.TLAAreas {
		specAreas = append(specAreas, a.Name)
		areaDir := filepath.Join(formalDir, a.Name)
		if _, err := os.Stat(filepath.Join(areaDir, "run.sh")); err != nil {
			t.Errorf("tests/formal/areas.json lists unknown area %q", a.Name)
			continue
		}
		files := formalSourceFiles(t, root, a.Name, a.Files)
		doc, err := os.ReadFile(filepath.Join(areaDir, "README.md"))
		if err != nil {
			t.Fatal(err)
		}
		_, codeMap, _ := strings.Cut(string(doc), "## Code map")
		codeMap, _, _ = strings.Cut(codeMap, "\n## ")
		for _, path := range sourcePath.FindAllString(codeMap, -1) {
			if !strings.HasSuffix(path, "_test.go") && !files[path] {
				t.Errorf("tests/formal/%s/README.md references %s missing from areas.json", a.Name, path)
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
		formalSourceFiles(t, root, p.Package, p.Files)
	}
	slices.Sort(specPropPkgs)
	diskPropPkgs := discoverPropertyPackages(t, root)
	if !slices.Equal(diskPropPkgs, specPropPkgs) {
		t.Errorf("tests/formal/areas.json property packages = %v, disk property/fuzz packages = %v", specPropPkgs, diskPropPkgs)
	}
}

func formalSourceFiles(t *testing.T, root, area string, patterns []string) map[string]bool {
	t.Helper()
	files := map[string]bool{}
	for _, pat := range patterns {
		matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat)))
		if err != nil || len(matches) == 0 {
			t.Errorf("tests/formal/areas.json (%s): pattern %q matches no files", area, pat)
		}
		for _, match := range matches {
			rel, err := filepath.Rel(root, match)
			if err != nil {
				t.Fatal(err)
			}
			files[filepath.ToSlash(rel)] = true
		}
	}
	if len(files) == 0 {
		t.Errorf("tests/formal/areas.json (%s): missing source files", area)
	}
	return files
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
			if d.IsDir() || (!strings.HasSuffix(d.Name(), "_property_test.go") && !strings.HasSuffix(d.Name(), "_fuzz_test.go")) {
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
	return slices.Sorted(maps.Keys(found))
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
		{[]string{"internal/account/auth/rotation.go"}, []string{"tla:oauth-refresh"}},
		{[]string{"internal/relay/daemon/follow.go"}, []string{"tla:daemon-handoff"}},
		{[]string{"internal/hooks/hookrun/state.go"}, []string{"tla:session-manifests"}},
		{[]string{"internal/agents/builtin/builtin.go"}, []string{"property:./internal/history/"}},
		{[]string{"internal/agents/claude/history_records.go", "internal/agents/claude/history_parse.go"}, []string{"property:./internal/history/", "property:./internal/agents/claude/"}},
		{[]string{"internal/agents/muse/parser.go"}, []string{"property:./internal/history/", "property:./internal/agents/muse/"}},
		{[]string{"internal/agents/antigravity/transcript.go"}, []string{"property:./internal/history/", "property:./internal/agents/antigravity/"}},
		{[]string{"tests/formal/history-queue/configs/queue-poison-unblocks.cfg"}, []string{"tla:history-queue"}},
		{[]string{"README.md"}, nil},
	}
	for _, tc := range cases {
		out, err := exec.Command(script, tc.args...).CombinedOutput()
		if err != nil {
			t.Fatalf("affected.sh %v failed: %v\n%s", tc.args, err, out)
		}
		if lines := strings.Fields(string(out)); !slices.Equal(lines, tc.want) {
			t.Errorf("affected.sh %v = %v, want %v", tc.args, lines, tc.want)
		}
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
		script := filepath.Join(formalDir, "affected.sh")
		badRef := exec.Command(script, "--git", "internal")
		badRef.Env = gitEnv
		if out, err := badRef.CombinedOutput(); err == nil {
			t.Fatalf("affected.sh accepted a path as a base ref: %q", out)
		}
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
		cmd := exec.Command(script, "--git", "HEAD")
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
				if len(fields) < 2 || len(fields) > 3 || expected[cfg+".cfg"] {
					t.Errorf("tests/formal/%s/expect.tsv:%d malformed or duplicate row for %s", area, i+1, cfg)
					continue
				}
				expected[cfg+".cfg"] = true
				if fields[1] == "pass" {
					passCount++
				} else if inv, ok := strings.CutPrefix(fields[1], "fail:"); !ok || (inv != "Deadlock" && !syms.operators[inv]) {
					t.Errorf("tests/formal/%s/expect.tsv:%d invalid verdict %q for %s.tla", area, i+1, fields[1], mod)
				}
				if len(fields) == 3 && !syms.operators[fields[2]] {
					t.Errorf("tests/formal/%s/expect.tsv:%d names unknown temporal property %q (not in %s.tla)", area, i+1, fields[2], mod)
				}
			} else {
				if len(fields) < 4 || len(fields) > 5 {
					t.Errorf("tests/formal/%s/breaks.tsv:%d malformed break for %s", area, i+1, cfg)
					continue
				}
				breakCount++
				if !syms.strings[fields[1]] {
					t.Errorf("tests/formal/%s/breaks.tsv:%d break %q does not appear as a string literal in %s.tla", area, i+1, fields[1], mod)
				}
				kind := "invariant"
				if len(fields) == 5 {
					kind = fields[4]
				}
				check, verdict := fields[2], fields[3]
				switch kind {
				case "invariant", "property":
					if !syms.operators[check] || verdict != "fail:"+check {
						t.Errorf("tests/formal/%s/breaks.tsv:%d invalid %s or verdict for %s.tla: %s", area, i+1, kind, mod, line)
					}
				case "deadlock":
					if check != "NoDeadlock" || verdict != "fail:Deadlock" {
						t.Errorf("tests/formal/%s/breaks.tsv:%d invalid deadlock check: %s", area, i+1, line)
					}
				default:
					t.Errorf("tests/formal/%s/breaks.tsv:%d unknown check kind %q", area, i+1, kind)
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
		case "INVARIANTS", "INVARIANT", "PROPERTIES", "PROPERTY", "SPECIFICATION", "INIT", "NEXT", "SYMMETRY", "CONSTRAINT", "ACTION_CONSTRAINT", "VIEW", "ALIAS":
			section = "CHECK"
			fields = fields[1:]
		case "CHECK_DEADLOCK":
			section = ""
			continue
		}
		switch section {
		case "CONSTANTS":
			checkCfgConstant(t, area, name, mod, i+1, trimmed, syms)
		case "CHECK":
			for _, op := range fields {
				if !syms.operators[op] {
					t.Errorf("tests/formal/%s/configs/%s:%d checks undefined TLA+ operator %q (not in %s.tla)", area, name, i+1, op, mod)
				}
			}
		}
	}
}

func checkCfgConstant(t *testing.T, area, name, mod string, line int, text string, syms tlaSymbols) {
	t.Helper()
	if m := tlaCfgAssign.FindStringSubmatch(text); m != nil && !syms.constants[m[1]] {
		t.Errorf("tests/formal/%s/configs/%s:%d assigns unknown TLA+ constant %q (not in %s.tla)", area, name, line, m[1], mod)
	}
}

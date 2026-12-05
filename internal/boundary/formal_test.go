package boundary

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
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

	for _, p := range spec.PropertyChecks {
		for _, pat := range p.Files {
			matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat)))
			if err != nil || len(matches) == 0 {
				t.Errorf("tests/formal/areas.json property check (%s): pattern %q matches no files", p.Package, pat)
			}
		}
	}
}

type tlaSymbols struct {
	constants map[string]bool
	operators map[string]bool
	strings   map[string]bool
}

var (
	tlaOpDef     = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)(?:\s*\([^)]*\))?\s*==`)
	tlaIdent     = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	tlaStringLit = regexp.MustCompile(`"([^"\\]+)"`)
	tlaCfgAssign = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*(?:=|<-)`)
)

func parseAreaTLASymbols(t *testing.T, areaDir, area string) tlaSymbols {
	t.Helper()
	syms := tlaSymbols{
		constants: map[string]bool{},
		operators: map[string]bool{},
		strings:   map[string]bool{},
	}
	matches, err := filepath.Glob(filepath.Join(areaDir, "*.tla"))
	if err != nil || len(matches) == 0 {
		t.Errorf("tests/formal/%s: no .tla files found", area)
		return syms
	}
	for _, p := range matches {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("tests/formal/%s: read %s: %v", area, filepath.Base(p), err)
			continue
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
	syms := parseAreaTLASymbols(t, areaDir, area)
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
			if tsv == "expect.tsv" {
				expected[cfg+".cfg"] = true
				if len(fields) >= 2 {
					if fields[1] == "pass" {
						passCount++
					} else if inv, ok := strings.CutPrefix(fields[1], "fail:"); ok && inv != "Deadlock" && !syms.operators[inv] {
						t.Errorf("tests/formal/%s/expect.tsv:%d names unknown TLA+ operator %q", area, i+1, inv)
					}
				}
				if len(fields) >= 3 && fields[2] != "" && !syms.operators[fields[2]] {
					t.Errorf("tests/formal/%s/expect.tsv:%d names unknown temporal property %q", area, i+1, fields[2])
				}
			} else {
				breakCount++
				if len(fields) >= 2 && !syms.strings[fields[1]] {
					t.Errorf("tests/formal/%s/breaks.tsv:%d break %q does not appear as a string literal in any .tla file", area, i+1, fields[1])
				}
				if len(fields) >= 3 && fields[2] != "NoDeadlock" && !syms.operators[fields[2]] {
					t.Errorf("tests/formal/%s/breaks.tsv:%d check %q is not defined in any .tla file", area, i+1, fields[2])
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
		checkFormalCfgFile(t, filepath.Join(areaDir, "configs", e.Name()), area, e.Name(), syms)
	}
}

func checkFormalCfgFile(t *testing.T, path, area, name string, syms tlaSymbols) {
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
				checkCfgConstant(t, area, name, i+1, strings.TrimSpace(strings.TrimPrefix(trimmed, head)), syms)
			}
			continue
		case "INVARIANTS", "INVARIANT":
			section = "CHECK"
			if len(fields) > 1 {
				checkCfgOp(t, area, name, i+1, fields[1], syms)
			}
			continue
		case "PROPERTIES", "PROPERTY":
			section = "CHECK"
			if len(fields) > 1 {
				checkCfgOp(t, area, name, i+1, fields[1], syms)
			}
			continue
		case "SPECIFICATION", "INIT", "NEXT", "SYMMETRY", "CONSTRAINT", "ACTION_CONSTRAINT", "VIEW", "CHECK_DEADLOCK", "ALIAS":
			section = ""
			continue
		}
		switch section {
		case "CONSTANTS":
			checkCfgConstant(t, area, name, i+1, trimmed, syms)
		case "CHECK":
			checkCfgOp(t, area, name, i+1, head, syms)
		}
	}
}

func checkCfgConstant(t *testing.T, area, name string, line int, text string, syms tlaSymbols) {
	t.Helper()
	if m := tlaCfgAssign.FindStringSubmatch(text); m != nil && !syms.constants[m[1]] {
		t.Errorf("tests/formal/%s/configs/%s:%d assigns unknown TLA+ constant %q", area, name, line, m[1])
	}
}

func checkCfgOp(t *testing.T, area, name string, line int, op string, syms tlaSymbols) {
	t.Helper()
	if !syms.operators[op] {
		t.Errorf("tests/formal/%s/configs/%s:%d checks undefined TLA+ operator %q", area, name, line, op)
	}
}

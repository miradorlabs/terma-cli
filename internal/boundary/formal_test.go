package boundary

import (
	"encoding/json"
	"os"
	"path/filepath"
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

func checkFormalTSVConfigs(t *testing.T, areaDir, area string) {
	t.Helper()
	expected := map[string]bool{}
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
			}
		}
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
	}
}

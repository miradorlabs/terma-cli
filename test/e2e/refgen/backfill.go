package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/refdiff"
	"github.com/miradorlabs/terma-cli/e2e/sourcelink"
)

func compared(from, to *Snapshot, old *Diff, meta harnessMeta, notes *changelogs, now time.Time, opt options) *Diff {
	h := to.Harness
	var note *ChangelogNote
	switch {
	case old != nil && old.Changelog != nil:
		note = old.Changelog
	case opt.fetch:
		note = notes.of(h, to.Version)
	}
	d := refdiff.New(from, to, note, now)
	c := sourcelink.Compare(h, from.Version, to.Version)
	if c == "" {
		c = meta.compare(from.Version, to.Version)
	}
	if c != "" {
		d.Source = &DiffSource{Compare: c}
	} else if old != nil {
		d.Source = old.Source
	}
	links := map[string]*SourceNote{}
	if old != nil {
		for _, oc := range old.Changes {
			if oc.Source != nil {
				links[oc.ID] = oc.Source
			}
		}
	}
	for i := range d.Changes {
		d.Changes[i].Source = links[d.Changes[i].ID]
		if d.Changes[i].Source == nil && opt.linker != nil {
			d.Changes[i].Source = opt.linker.link(h, from.Version, to.Version, &d.Changes[i])
		}
	}
	return d
}

func sameComparison(old, d *Diff) bool {
	at := *d
	at.GeneratedAt = old.GeneratedAt
	return reflect.DeepEqual(jsonOf(old), jsonOf(&at))
}

func addFlags(dir string, from []string) error {
	for _, f := range from {
		parts := strings.SplitN(f, "=", 3)
		if len(parts) != 3 {
			return fmt.Errorf("-flags-from %q: want harness=version=path", f)
		}
		if err := addFlagsOf(dir, buildID{parts[0], parts[1]}, parts[2]); err != nil {
			return fmt.Errorf("-flags-from %s %s: %w", parts[0], parts[1], err)
		}
	}
	return nil
}

func addFlagsOf(dir string, id buildID, executable string) error {
	if err := checkBuild(id); err != nil {
		return err
	}
	page := filepath.Join(dir, id.harness, "versions", id.version+".json")
	var s Snapshot
	if err := readJSON(page, &s); err != nil {
		return err
	}
	data, err := os.ReadFile(executable)
	if err != nil {
		return err
	}
	if size, _ := s.Binary["size_bytes"].(float64); int64(size) != int64(len(data)) {
		return fmt.Errorf("%s is %d bytes, the published build %d", executable, len(data), int64(size))
	}
	version := id.version
	if agent, ok := s.Binary["agent"].(map[string]any); ok {
		version, _ = agent["version"].(string)
	}
	named := regexp.MustCompile(`(^|[^0-9.])` + regexp.QuoteMeta(version) + `([^0-9]|$)`)
	if version == "" || !named.Match(data) {
		return fmt.Errorf("%s does not name the version %q", executable, version)
	}
	names, stems := e2e.InternalFlagsOf(id.harness, data)
	if stems == "" {
		return errors.New("no internal flags in it")
	}
	s.Binary["internal_flags"], s.Binary["internal_flag_stems"] = names, stems
	return writeJSON(page, &s)
}

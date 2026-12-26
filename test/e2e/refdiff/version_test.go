package refdiff

import (
	"cmp"
	"os"
	"strings"
	"testing"
)

func TestVersionOrder(t *testing.T) {
	ordered := []string{
		"",
		"0.2.1-rc.1", "0.2.1-rc.9", "0.2.1-rc.10", "0.2.1", "0.2.2-rc.1",
		"1.0.0-1", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0",
		"1.0.1", "1.0.5", "1.0.5+a", "1.0.5+b", "1.0.5+b.2", "1.0.10",
		"1.2", "1.2.0", "1.2.1",
		"2.1.9", "2.1.10", "2.1.300",
		"26.1029.70936", "26.1030.1",
	}
	for i := range ordered {
		for j := range ordered {
			if got, want := VersionCompare(ordered[i], ordered[j]), cmp.Compare(i, j); cmp.Compare(got, 0) != want {
				t.Errorf("VersionCompare(%q, %q) = %d, want sign %d", ordered[i], ordered[j], got, want)
			}
		}
	}
}

func TestShellSortsWithVersionsort(t *testing.T) {
	for _, script := range []string{"../reference/new-builds.sh", "../reference/backfill.sh"} {
		data, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		s := string(data)
		if strings.Contains(s, "sort -V") {
			t.Errorf("%s sorts with sort -V", script)
		}
		if !strings.Contains(s, "./refdiff/cmd/versionsort") || !strings.Contains(s, "vsort()") {
			t.Errorf("%s does not sort with refdiff/cmd/versionsort", script)
		}
	}
}

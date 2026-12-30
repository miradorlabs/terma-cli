package harness

import (
	"slices"
	"testing"
)

func TestParseVersion(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][]int{"1.2.4": {1, 2, 4}, "v1.5": {1, 5, 0}, "1.5.15-beta+x": {1, 5, 15}, "2": {2, 0, 0}} {
		if got, ok := ParseVersion(in); !ok || !slices.Equal(got, want) {
			t.Errorf("ParseVersion(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	if _, ok := ParseVersion("agy"); ok {
		t.Error("parsed a version from no number")
	}
}

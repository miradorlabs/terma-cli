package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestWrapStep(t *testing.T) {
	for _, tc := range []struct {
		name, step string
		width      int
		want       []string
	}{
		{"wraps at width", "one two three four", 9, []string{"one two", "three", "four"}},
		{"keeps a command whole", "then run `terma setup --org acme` now", 12, []string{"then run", "`terma setup --org acme`", "now"}},
		{"keeps line breaks", "first line\nsecond", 80, []string{"first line", "second"}},
	} {
		if got := wrapStep(tc.step, tc.width); !slices.Equal(got, tc.want) {
			t.Errorf("%s: wrapStep(%q, %d) = %q, want %q", tc.name, tc.step, tc.width, got, tc.want)
		}
	}
}

func TestSetupUIDoesNotWrapAPipe(t *testing.T) {
	var buf bytes.Buffer
	u := newSetupUI(&buf, false)
	long := strings.Repeat("word ", 30)
	u.Caution("Conflict", long)
	u.Then(long)
	u.finish()
	if strings.Count(buf.String(), strings.TrimSpace(long)) != 2 {
		t.Fatalf("wrapped a pipe's output:\n%s", buf.String())
	}
}

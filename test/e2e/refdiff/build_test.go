package refdiff

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func built(version string, binary map[string]any) *Snapshot {
	return &Snapshot{Harness: "claude", Version: version, Platform: "darwin/arm64", Binary: binary}
}

func TestBuildIsNotAChange(t *testing.T) {
	a := built("1", map[string]any{"form": "executable", "size_bytes": float64(339_628_400),
		"internal_flags": []any{"tengu_kind_orbit"}, "internal_flag_stems": "kind_orb"})
	b := built("2", map[string]any{"form": "executable", "size_bytes": float64(339_611_984),
		"internal_flags": []any{"tengu_kind_orbit", "tengu_staged_sutton"}, "internal_flag_stems": "kind_orb staged_sut"})
	d := New(a, b, nil, time.Now())
	if len(d.Changes) != 0 || d.Summary.Changes != 0 {
		t.Errorf("changes = %+v", d.Changes)
	}
	got, _ := json.Marshal(d.Build)
	if want := `{"platform":"darwin/arm64","size_bytes":{"before":339628400,"after":339611984},"internal_flags":{"added":["tengu_staged_sutton"],"removed":[]}}`; string(got) != want {
		t.Errorf("build = %s\nwant %s", got, want)
	}
}

func TestBuildSaysOnlyWhatBothCapturesSaw(t *testing.T) {
	size := func(n float64) map[string]any { return map[string]any{"form": "executable", "size_bytes": n} }
	flagged := size(2)
	flagged["internal_flags"], flagged["internal_flag_stems"] = []any{"tengu_staged_sutton"}, "staged_sut"
	if b := BuildOf(built("1", size(1)), built("2", flagged)); b == nil || b.SizeBytes == nil || b.InternalFlags != nil {
		t.Errorf("flags claimed against a build whose flags were never read: %+v", b)
	}
	if b := BuildOf(built("1", nil), built("2", size(2))); b != nil {
		t.Errorf("a size claimed against none: %+v", b)
	}
	other := built("2", size(2))
	other.Platform = "linux/amd64"
	if b := BuildOf(built("1", size(1)), other); b != nil {
		t.Errorf("two platforms' builds compared: %+v", b)
	}
	if b := BuildOf(built("1", size(1)), built("2", map[string]any{"form": "package", "size_bytes": float64(2)})); b != nil {
		t.Errorf("an executable compared with a package: %+v", b)
	}
	app := func(n float64) map[string]any {
		return map[string]any{"form": "executable", "size_bytes": float64(5), "app": map[string]any{"size_bytes": n}}
	}
	if b := BuildOf(built("1", app(10)), built("2", app(12))); b == nil || *b.SizeBytes != (SizeStep{Before: 10, After: 12}) {
		t.Errorf("a desktop app's size is its bundle's: %+v", b)
	}
}

func TestShortNote(t *testing.T) {
	for text, want := range map[string]string{
		"- Bug fixes and reliability improvements\n": "Bug fixes and reliability improvements",
		"- Added a\n- Fixed b":                       "",
		"## Heading":                                 "",
		strings.Repeat("a", 141):                     "",
		"":                                           "",
	} {
		if got := ShortNote(&ChangelogNote{Text: text}); got != want {
			t.Errorf("ShortNote(%q) = %q, want %q", text, got, want)
		}
	}
	if ShortNote(nil) != "" || ShortNote(&ChangelogNote{Text: "- cut", Truncated: true}) != "" {
		t.Error("a missing or cut note was quoted")
	}
}

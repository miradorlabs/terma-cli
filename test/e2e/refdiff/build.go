package refdiff

import (
	"slices"
	"strings"
)

type Build struct {
	Platform      string     `json:"platform"`
	SizeBytes     *SizeStep  `json:"size_bytes,omitempty"`
	InternalFlags *FlagsStep `json:"internal_flags,omitempty"`
}

type SizeStep struct {
	Before int64 `json:"before"`
	After  int64 `json:"after"`
}

type FlagsStep struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

const (
	flagStemLetters  = 3
	maxShortNoteRune = 140
)

func BuildOf(a, b *Snapshot) *Build {
	if a.Platform == "" || a.Platform != b.Platform {
		return nil
	}
	out := &Build{Platform: b.Platform, SizeBytes: sizeStep(a.Binary, b.Binary), InternalFlags: flagsStep(a.Binary, b.Binary)}
	if out.SizeBytes == nil && out.InternalFlags == nil {
		return nil
	}
	return out
}

func sizeStep(a, b map[string]any) *SizeStep {
	appA, inA := a["app"].(map[string]any)
	appB, inB := b["app"].(map[string]any)
	if inA != inB || a["form"] != b["form"] {
		return nil
	}
	if inA {
		a, b = appA, appB
	}
	before, okA := bytesOf(a["size_bytes"])
	after, okB := bytesOf(b["size_bytes"])
	if !okA || !okB {
		return nil
	}
	return &SizeStep{Before: before, After: after}
}

func bytesOf(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), n > 0
	case int64:
		return n, n > 0
	}
	return 0, false
}

func flagsStep(a, b map[string]any) *FlagsStep {
	stemsA, okA := a["internal_flag_stems"].(string)
	stemsB, okB := b["internal_flag_stems"].(string)
	if !okA || !okB {
		return nil
	}
	return &FlagsStep{Added: flagsMissingFrom(stemsA, b["internal_flags"]), Removed: flagsMissingFrom(stemsB, a["internal_flags"])}
}

func flagsMissingFrom(stems string, names any) []string {
	have := map[string]bool{}
	for s := range strings.FieldsSeq(stems) {
		have[s] = true
	}
	out := []string{}
	list, _ := names.([]any)
	for _, v := range list {
		name, _ := v.(string)
		stem := FlagStem(name)
		if _, bare, ok := strings.Cut(stem, "_"); ok && !have[bare] {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func FlagStem(name string) string {
	prefix, rest, _ := strings.Cut(name, "_")
	first, second, ok := strings.Cut(rest, "_")
	if !ok || first == "" || len(second) < flagStemLetters {
		return ""
	}
	return prefix + "_" + first + "_" + second[:flagStemLetters]
}

func ShortNote(n *ChangelogNote) string {
	if n == nil {
		return ""
	}
	text := strings.TrimSpace(n.Text)
	for _, bullet := range []string{"- ", "* ", "• "} {
		text = strings.TrimSpace(strings.TrimPrefix(text, bullet))
	}
	if n.Truncated || strings.Contains(text, "\n") || strings.HasPrefix(text, "#") || len([]rune(text)) > maxShortNoteRune {
		return ""
	}
	return text
}

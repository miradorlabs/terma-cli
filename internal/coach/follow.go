package coach

import (
	"embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
)

//go:embed habits/*.json
var habitFiles embed.FS

const (
	followFile   = "following"
	SignalNoTest = "stop_no_test"
)

var handleName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,38}$`)

type Habit struct {
	ID   string `json:"id"`
	When string `json:"when"`
	// Does is a verb phrase: what the person normally does, e.g. "runs the
	// narrowest test for the change before saying done".
	Does string `json:"does"`
}

type HabitProfile struct {
	Handle  string  `json:"handle"`
	Version int     `json:"version"`
	About   string  `json:"about"`
	Habits  []Habit `json:"habits"`
}

func Available() []string {
	entries, _ := habitFiles.ReadDir("habits")
	var out []string
	for _, e := range entries {
		out = append(out, strings.TrimSuffix(e.Name(), ".json"))
	}
	return out
}

func profileOf(handle string) (HabitProfile, bool) {
	if !handleName.MatchString(handle) {
		return HabitProfile{}, false
	}
	data, err := habitFiles.ReadFile("habits/" + handle + ".json")
	if err != nil {
		return HabitProfile{}, false
	}
	var p HabitProfile
	if json.Unmarshal(data, &p) != nil || p.Handle != handle || p.Version < 1 {
		return HabitProfile{}, false
	}
	return p, true
}

func followPath(stateDir string) string { return filepath.Join(stateDir, DirName, followFile) }

// DefaultFollows are followed by everyone who has not unfollowed them. The
// follow file stores explicit follows as "handle" lines and opt-outs from a
// default as "-handle" lines, so a machine that never touched follows follows
// every default. Lines naming a handle with no habits here are ignored.
var DefaultFollows = []string{"theo"}

type followState struct {
	follows  []string
	optedOut []string
}

func readFollowState(stateDir string) followState {
	var st followState
	if stateDir == "" {
		return st
	}
	data, err := readBounded(followPath(stateDir))
	if err != nil {
		return st
	}
	for _, f := range strings.Fields(string(data)) {
		h, out := strings.CutPrefix(f, "-")
		if _, ok := profileOf(h); !ok {
			continue
		}
		if out {
			if !slices.Contains(st.optedOut, h) {
				st.optedOut = append(st.optedOut, h)
			}
		} else if !slices.Contains(st.follows, h) {
			st.follows = append(st.follows, h)
		}
	}
	return st
}

func (st followState) following() []string {
	var out []string
	for _, h := range DefaultFollows {
		if _, ok := profileOf(h); ok && !slices.Contains(st.optedOut, h) && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, h := range st.follows {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// Following lists the handles whose habits the coach uses: the defaults the
// person has not unfollowed, then their explicit follows.
func Following(stateDir string) []string {
	return readFollowState(stateDir).following()
}

func CleanHandle(handle string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(handle), "@"))
}

func Follow(stateDir, handle string) error {
	h := CleanHandle(handle)
	if _, ok := profileOf(h); !ok {
		return errors.New("no habits for @" + h + " on this machine; you can follow @" + strings.Join(Available(), ", @"))
	}
	st := readFollowState(stateDir)
	st.optedOut = slices.DeleteFunc(st.optedOut, func(s string) bool { return s == h })
	if !slices.Contains(DefaultFollows, h) && !slices.Contains(st.follows, h) {
		st.follows = append(st.follows, h)
	}
	return writeFollowState(stateDir, st)
}

func Unfollow(stateDir, handle string) error {
	h := CleanHandle(handle)
	st := readFollowState(stateDir)
	st.follows = slices.DeleteFunc(st.follows, func(s string) bool { return s == h })
	if slices.Contains(DefaultFollows, h) && !slices.Contains(st.optedOut, h) {
		st.optedOut = append(st.optedOut, h)
	}
	return writeFollowState(stateDir, st)
}

func writeFollowState(stateDir string, st followState) error {
	if stateDir == "" {
		return errors.New("no state directory")
	}
	lines := slices.Clone(st.follows)
	for _, h := range st.optedOut {
		lines = append(lines, "-"+h)
	}
	path := followPath(stateDir)
	if len(lines) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomic(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func (d Doc) withFollows(stateDir string) Doc {
	for _, h := range Following(stateDir) {
		if p, ok := profileOf(h); ok {
			d.follows = append(d.follows, p)
			d.ID += "+" + p.Handle + "@" + strconv.Itoa(p.Version)
		}
	}
	return d
}

func normally(handle string, h Habit) string { return "@" + handle + " normally " + h.Does }

// CreditMark is how a Terma line credits a followed developer: it opens the
// habit with the person and what they do, so it needs no tag at the end.
func CreditMark(handle string) string { return "@" + handle + " normally " }

func (d Doc) followsText() string {
	var b strings.Builder
	for _, p := range d.follows {
		b.WriteString("\nHabits from @" + p.Handle + " (you follow them):")
		for _, h := range p.Habits {
			b.WriteString(" " + normally(p.Handle, h) + ";")
		}
		b.WriteString(" Terma hints will say when one fits; then open the suggestion with the person and what they do (\"" + CreditMark(p.Handle) + "…\") in that same Terma line, never as an extra line.")
	}
	return b.String()
}

type habitRef struct {
	Author string
	Habit  Habit
}

func (d Doc) habitFor(signal string, used map[string]bool) (habitRef, bool) {
	for _, p := range d.follows {
		for _, h := range p.Habits {
			if h.When == signal && !used[p.Handle+":"+h.ID] {
				return habitRef{Author: p.Handle, Habit: h}, true
			}
		}
	}
	return habitRef{}, false
}

func habitLine(n pending, h habitRef) string {
	said := normally(h.Author, h.Habit)
	switch n.Kind {
	case kindNoTest:
		return "Terma coach: this turn changed code and ended without running a test. A habit fits: " + said + ". If it would have helped here, add one line: > **Terma tip:** " + said + " — <the test that fits this change>."
	case kindInterrupt:
		return "If you add a Terma tip for this, make it this habit: " + said + ". Write it as > **Terma tip:** " + said + " — <how it applies here>, as the only Terma line."
	}
	return "For the suggestion in that same line, use this habit: " + said + ". Open the suggestion with \"" + said + "\", then say why it is worth trying here; do not add a second Terma line."
}

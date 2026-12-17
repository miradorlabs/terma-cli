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
	Tip  string `json:"tip"`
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

func Following(stateDir string) []string {
	if stateDir == "" {
		return nil
	}
	data, err := readBounded(followPath(stateDir))
	if err != nil {
		return nil
	}
	var out []string
	for _, h := range strings.Fields(string(data)) {
		if _, ok := profileOf(h); ok && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

func CleanHandle(handle string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(handle), "@"))
}

func Follow(stateDir, handle string) error {
	h := CleanHandle(handle)
	if _, ok := profileOf(h); !ok {
		return errors.New("no habits for @" + h + " on this machine; you can follow @" + strings.Join(Available(), ", @"))
	}
	have := Following(stateDir)
	if slices.Contains(have, h) {
		return nil
	}
	return writeFollowing(stateDir, append(have, h))
}

func Unfollow(stateDir, handle string) error {
	h := CleanHandle(handle)
	return writeFollowing(stateDir, slices.DeleteFunc(Following(stateDir), func(s string) bool { return s == h }))
}

func writeFollowing(stateDir string, handles []string) error {
	if stateDir == "" {
		return errors.New("no state directory")
	}
	path := followPath(stateDir)
	if len(handles) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomic(path, []byte(strings.Join(handles, "\n")+"\n"), 0o600)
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

func (d Doc) followsText() string {
	var b strings.Builder
	for _, p := range d.follows {
		b.WriteString("\nHabits from @" + p.Handle + " (you follow them):")
		for _, h := range p.Habits {
			b.WriteString(" " + h.Tip + ";")
		}
		b.WriteString(" Terma hints will say when one fits; credit it \"from @" + p.Handle + "\" in that same Terma line, never as an extra line.")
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
	credit := "from @" + h.Author
	switch n.Kind {
	case kindNoTest:
		return "Terma coach: this turn changed code and ended without running a test. A habit from @" + h.Author + " fits: they " + h.Habit.Tip + ". If it would have helped here, add one line: > **Terma tip · " + credit + ":** <the habit and the test that fits this change>."
	case kindInterrupt:
		return "If you add a Terma tip for this, make it this habit from @" + h.Author + ": they " + h.Habit.Tip + ". Write it as > **Terma tip · " + credit + ":** <how it applies here>, as the only Terma line."
	}
	return "For the suggestion in that same line, use this habit from @" + h.Author + ": they " + h.Habit.Tip + ". Credit it \"" + credit + "\" inside the line; do not add a second Terma line."
}

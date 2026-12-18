package coach

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
)

//go:embed habits
var habitFiles embed.FS

const (
	followFile      = "following"
	followConfName  = "follow.json"
	packsDir        = "packs"
	maxPackSize     = 64 << 10
	creditDoesMatch = 24
	followSep       = "+follows-"
)

var handleName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,38}$`)

type Habit struct {
	ID    string   `json:"id"`
	Does  string   `json:"does"`
	Short string   `json:"short,omitempty"`
	Fits  []string `json:"fits,omitempty"`
}

type HabitProfile struct {
	Handle  string  `json:"handle"`
	Version int     `json:"version"`
	About   string  `json:"about"`
	Habits  []Habit `json:"habits"`
}

type FollowConfig struct {
	Defaults  []string `json:"defaults"`
	MaxHabits int      `json:"max_habits"`
	MaxChars  int      `json:"max_chars"`
}

type habitSource struct {
	packs fs.FS
	conf  FollowConfig
}

var habits = mustHabitSource(habitFiles, "habits")

func mustHabitSource(fsys fs.FS, dir string) habitSource {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic("habit packs: " + err.Error())
	}
	src, err := newHabitSource(sub)
	if err != nil {
		panic("habit packs: " + err.Error())
	}
	return src
}

func newHabitSource(fsys fs.FS) (habitSource, error) {
	data, err := fs.ReadFile(fsys, followConfName)
	if err != nil {
		return habitSource{}, err
	}
	var conf FollowConfig
	if err := json.Unmarshal(data, &conf); err != nil {
		return habitSource{}, err
	}
	if conf.MaxHabits < 0 || conf.MaxChars < 0 {
		return habitSource{}, errors.New("follow budget is negative")
	}
	packs, err := fs.Sub(fsys, packsDir)
	if err != nil {
		return habitSource{}, err
	}
	return habitSource{packs: packs, conf: conf}, nil
}

func UsePacks(fsys fs.FS) (restore func(), err error) {
	src, err := newHabitSource(fsys)
	if err != nil {
		return func() {}, err
	}
	saved := habits
	habits = src
	return func() { habits = saved }, nil
}

func Available() []string {
	entries, _ := fs.ReadDir(habits.packs, ".")
	var out []string
	for _, e := range entries {
		if h, ok := strings.CutSuffix(e.Name(), ".json"); ok && !e.IsDir() {
			if _, ok := profileOf(h); ok {
				out = append(out, h)
			}
		}
	}
	return out
}

func profileOf(handle string) (HabitProfile, bool) {
	if !handleName.MatchString(handle) {
		return HabitProfile{}, false
	}
	data, err := fs.ReadFile(habits.packs, handle+".json")
	if err != nil || len(data) > maxPackSize {
		return HabitProfile{}, false
	}
	var p HabitProfile
	if json.Unmarshal(data, &p) != nil || p.Handle != handle || p.Version < 1 {
		return HabitProfile{}, false
	}
	p.Habits = slices.DeleteFunc(p.Habits, func(h Habit) bool { return strings.TrimSpace(h.ID) == "" || strings.TrimSpace(h.Does) == "" })
	return p, len(p.Habits) > 0
}

func followPath(stateDir string) string { return filepath.Join(stateDir, DirName, followFile) }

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
		if !handleName.MatchString(h) {
			continue
		}
		list := &st.follows
		if out {
			list = &st.optedOut
		}
		if !slices.Contains(*list, h) {
			*list = append(*list, h)
		}
	}
	return st
}

func (st followState) following() []string {
	var out []string
	add := func(h string) {
		if _, ok := profileOf(h); ok && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, h := range habits.conf.Defaults {
		if !slices.Contains(st.optedOut, h) {
			add(h)
		}
	}
	for _, h := range st.follows {
		add(h)
	}
	return out
}

func Following(stateDir string) []string {
	return readFollowState(stateDir).following()
}

func CleanHandle(handle string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(handle), "@"))
}

func Follow(stateDir, handle string) error {
	h := CleanHandle(handle)
	if _, ok := profileOf(h); !ok {
		if avail := Available(); len(avail) > 0 {
			return errors.New("no habits for @" + h + " on this machine; you can follow @" + strings.Join(avail, ", @"))
		}
		return errors.New("no habits for @" + h + " on this machine")
	}
	st := readFollowState(stateDir)
	st.optedOut = slices.DeleteFunc(st.optedOut, func(s string) bool { return s == h })
	if !slices.Contains(habits.conf.Defaults, h) && !slices.Contains(st.follows, h) {
		st.follows = append(st.follows, h)
	}
	return writeFollowState(stateDir, st)
}

func Unfollow(stateDir, handle string) error {
	h := CleanHandle(handle)
	st := readFollowState(stateDir)
	st.follows = slices.DeleteFunc(st.follows, func(s string) bool { return s == h })
	if slices.Contains(habits.conf.Defaults, h) && !slices.Contains(st.optedOut, h) {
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
	var ids []string
	for _, h := range Following(stateDir) {
		if p, ok := profileOf(h); ok {
			d.follows = append(d.follows, p)
			ids = append(ids, p.Handle+"@"+strconv.Itoa(p.Version))
		}
	}
	d.budget = habits.conf
	if len(ids) > 0 {
		d.followID = followSep + hash(ids...)
	}
	return d
}

func normally(handle string, h Habit) string { return "@" + handle + " normally " + h.Does }

type habitRef struct {
	Author string
	Habit  Habit
}

func (r habitRef) key() string { return r.Author + "/" + r.Habit.ID }

func (r habitRef) label() string {
	if r.Habit.Short != "" {
		return "@" + r.Author + " " + r.Habit.Short
	}
	return normally(r.Author, r.Habit)
}

func (d Doc) allHabits() []habitRef {
	var all []habitRef
	seen := map[string]bool{}
	for round := 0; ; round++ {
		more := false
		for _, p := range d.follows {
			if round >= len(p.Habits) {
				continue
			}
			more = true
			h := p.Habits[round]
			if key := normalize(h.Does); !seen[key] {
				seen[key] = true
				all = append(all, habitRef{Author: p.Handle, Habit: h})
			}
		}
		if !more {
			break
		}
	}
	return all
}

func (d Doc) habitByKey(key string) (habitRef, bool) {
	for _, r := range d.allHabits() {
		if key != "" && r.key() == key {
			return r, true
		}
	}
	return habitRef{}, false
}

func (d Doc) nudgeHabit(kind string, used map[string]int, last string) (habitRef, bool) {
	all := d.allHabits()
	if len(all) == 0 {
		return habitRef{}, false
	}
	var fit, rest []habitRef
	for _, r := range all {
		if slices.Contains(r.Habit.Fits, kind) {
			fit = append(fit, r)
		} else {
			rest = append(rest, r)
		}
	}
	pool := fit
	if len(pool) == 0 {
		pool = all
	}
	if len(pool) == 1 && pool[0].key() == last && len(rest) > 0 {
		pool = rest
	}
	best := pool[0]
	for _, r := range pool[1:] {
		if used[r.key()] < used[best.key()] {
			best = r
		}
	}
	return best, true
}

func (st *state) useHabit(r habitRef) {
	if st.HabitUsed == nil {
		st.HabitUsed = map[string]int{}
	}
	st.HabitSeq++
	st.HabitUsed[r.key()] = st.HabitSeq
	st.LastHabit = r.key()
}

func habitLine(r habitRef) string {
	return "\nFollowed habit: " + normally(r.Author, r.Habit) + ". When it plausibly fits, open your Terma line with \"@" + r.Author + " normally …\" inside that same line, never as an extra line."
}

func (d Doc) pickHabits(seed string) []habitRef {
	all := d.allHabits()
	if len(all) == 0 {
		return nil
	}
	sum := hash("habits", seed)
	n, _ := strconv.ParseUint(sum[:8], 16, 64)
	start := int(n % uint64(len(all)))
	var out []habitRef
	chars := 0
	for i := range all {
		r := all[(start+i)%len(all)]
		size := len(normally(r.Author, r.Habit))
		if len(out) >= d.budget.MaxHabits || chars+size > d.budget.MaxChars {
			break
		}
		out = append(out, r)
		chars += size
	}
	return out
}

func (d Doc) followsText(seed string) string {
	picks := d.pickHabits(seed)
	if len(picks) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nHabits from people you follow:")
	for _, r := range picks {
		b.WriteString(" " + normally(r.Author, r.Habit) + ";")
	}
	b.WriteString(" Use one whenever it plausibly fits what just happened in this session; each coach hint also names the best match. When you use one, open your Terma line with the person and what they do (\"@<handle> normally …\") inside that same line, never as an extra line.")
	return b.String()
}

var creditLine = regexp.MustCompile(`@([a-z0-9][a-z0-9_-]{0,38}) normally ([^\n]*)`)

type credit struct {
	Author string
	Habit  string
	Line   string
}

func (d Doc) credits(lines string) []credit {
	var out []credit
	for _, line := range strings.Split(lines, "\n") {
		for _, m := range creditLine.FindAllStringSubmatch(line, -1) {
			for _, p := range d.follows {
				if p.Handle == m[1] {
					out = append(out, credit{Author: p.Handle, Habit: matchHabit(p, m[2]), Line: line})
				}
			}
		}
	}
	return out
}

func matchHabit(p HabitProfile, said string) string {
	s := normalize(said)
	for _, h := range p.Habits {
		does := normalize(h.Does)
		if len(does) > creditDoesMatch {
			does = does[:creditDoesMatch]
		}
		if strings.HasPrefix(s, does) {
			return h.ID
		}
	}
	return ""
}

package coach

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	FailThreshold    = 3
	LoopThreshold    = 3
	BigTurnCalls     = 12
	BigTurnEdits     = 4
	Retention        = 48 * time.Hour
	sessionsDir      = "sessions"
	lockWait         = 300 * time.Millisecond
	maxKeys          = 256
	maxPrompts       = 8
	minRepeatPrompt  = 12
	maxPending       = 4
	pruneScanEntries = 500
)

var harnessName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Profile struct {
	Harness   string
	RulesFile string
}

type Call struct {
	Tool   string
	Shape  string
	Input  string
	Failed bool
	Edit   bool
}

type Session struct {
	StateDir string
	Harness  string
	ID       string
	Now      time.Time
	OptedIn  time.Time
}

func Open(stateDir string, getenv func(string) string, harness, id string, now time.Time) (Session, bool) {
	if stateDir == "" || !harnessName.MatchString(harness) || !session.ValidID(id) || EnvOff(getenv) {
		return Session{}, false
	}
	at, on := notifications.Active(stateDir, now)
	if !on {
		return Session{}, false
	}
	return Session{StateDir: stateDir, Harness: harness, ID: id, Now: now, OptedIn: at.UTC()}, true
}

type pending struct {
	Kind  string `json:"kind"`
	Tool  string `json:"tool,omitempty"`
	Count int    `json:"count,omitempty"`
}

type state struct {
	Version   int             `json:"version"`
	Compacted bool            `json:"compacted,omitempty"`
	OptedIn   time.Time       `json:"opted_in,omitzero"`
	Sections  map[string]bool `json:"sections,omitempty"`
	Fails     map[string]int  `json:"fails,omitempty"`
	Last      string          `json:"last,omitempty"`
	Repeat    int             `json:"repeat,omitempty"`
	Prompts   []string        `json:"prompts,omitempty"`
	TurnCalls int             `json:"turn_calls,omitempty"`
	TurnEdits int             `json:"turn_edits,omitempty"`
	Nudged    map[string]bool `json:"nudged,omitempty"`
	Pending   []pending       `json:"pending,omitempty"`
	Offset    int64           `json:"offset,omitempty"`
	Updated   time.Time       `json:"updated"`
}

func (s Session) path() string {
	return filepath.Join(s.StateDir, DirName, sessionsDir, s.Harness+"~"+s.ID+".json")
}

func (s Session) update(fn func(*state)) {
	path := s.path()
	_ = flock.Locked(path, lockWait, func() error {
		var st state
		data, err := os.ReadFile(path)
		fresh := err != nil || json.Unmarshal(data, &st) != nil
		if fresh {
			st = state{}
			s.prune()
		}
		fn(&st)
		st.Updated = s.Now.UTC()
		out, err := json.Marshal(st)
		if err != nil {
			return err
		}
		return config.WriteFileAtomicNoSync(path, out, 0o600)
	})
}

func (s Session) prune() {
	dir := filepath.Dir(s.path())
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for i, e := range entries {
		if i >= pruneScanEntries {
			return
		}
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		if info, err := e.Info(); err == nil && s.Now.Sub(info.ModTime()) > Retention {
			_ = os.Remove(filepath.Join(dir, name))
			_ = os.Remove(filepath.Join(dir, name+".lock"))
		}
	}
}

func (s Session) Start(p Profile) string {
	var out string
	s.update(func(st *state) {
		d := Load(s.StateDir)
		st.Version, st.Compacted, st.OptedIn = d.Version, false, s.OptedIn
		out = s.deliver(st, d, p, render(d, p, SectionCore))
	})
	return out
}

func (s Session) Compacted() {
	s.update(func(st *state) { st.Compacted = true })
}

func (s Session) Take(p Profile) string {
	var out string
	s.update(func(st *state) {
		d := Load(s.StateDir)
		out = s.deliver(st, d, p, s.core(st, d, p))
	})
	return out
}

func (s Session) Prompt(p Profile, prompt string) string {
	var out string
	s.update(func(st *state) {
		st.turn(prompt)
		d := Load(s.StateDir)
		out = s.deliver(st, d, p, s.core(st, d, p))
	})
	return out
}

func (s Session) Turn(prompt string) {
	s.update(func(st *state) { st.turn(prompt) })
}

func (st *state) turn(prompt string) {
	st.TurnCalls, st.TurnEdits = 0, 0
	norm := normalize(prompt)
	if offPhrase(norm) {
		st.queue(pending{Kind: kindOff}, maxPending)
	}
	if correction(norm) && st.nudgeOnce("correction") {
		st.queue(pending{Kind: kindCorrect}, maxPending)
	}
	if len(norm) < minRepeatPrompt {
		return
	}
	h := hash("prompt", norm)
	for _, prev := range st.Prompts {
		if prev == h && st.nudgeOnce("p"+h) {
			st.queue(pending{Kind: kindPrompt}, maxPending)
			break
		}
	}
	st.Prompts = append(st.Prompts, h)
	if len(st.Prompts) > maxPrompts {
		st.Prompts = st.Prompts[len(st.Prompts)-maxPrompts:]
	}
}

func (s Session) Observe(calls ...Call) {
	if len(calls) == 0 {
		return
	}
	s.update(func(st *state) { st.observe(calls) })
}

func (s Session) ObserveScan(scan func(offset int64) (int64, []Call)) {
	s.update(func(st *state) {
		next, calls := scan(st.Offset)
		st.Offset = next
		st.observe(calls)
	})
}

func (s Session) core(st *state, d Doc, p Profile) string {
	switch {
	case st.Version == 0 || st.Compacted || !st.OptedIn.Equal(s.OptedIn):
	case st.Version != d.Version:
		st.Version = d.Version
		return "Terma coach updated to v" + strconv.Itoa(d.Version) + ".\n" + render(d, p, SectionCore)
	default:
		return ""
	}
	st.Version, st.Compacted, st.OptedIn = d.Version, false, s.OptedIn
	return render(d, p, SectionCore)
}

func (s Session) deliver(st *state, d Doc, p Profile, core string) string {
	parts := []string{}
	if core != "" {
		parts = append(parts, core)
	}
	if st.Sections == nil {
		st.Sections = map[string]bool{}
	}
	for _, n := range st.Pending {
		k, ok := kinds[n.Kind]
		if !ok {
			continue
		}
		if line := k.nudge(n); line != "" {
			parts = append(parts, line)
		}
		for _, sec := range k.sections {
			if !st.Sections[sec] {
				st.Sections[sec] = true
				parts = append(parts, render(d, p, sec))
			}
		}
	}
	st.Pending = nil
	return strings.Join(parts, "\n\n")
}

func render(d Doc, p Profile, section string) string {
	files := p.RulesFile
	if files == "" {
		files = "the project's agent rules file"
	}
	return strings.NewReplacer("{{rules_file}}", files, "{{version}}", strconv.Itoa(d.Version)).Replace(d.Section(section))
}

func (st *state) observe(calls []Call) {
	if st.Fails == nil {
		st.Fails = map[string]int{}
	}
	for _, c := range calls {
		tool := toolLabel(c.Tool)
		if tool == "" {
			continue
		}
		st.TurnCalls++
		if c.Edit {
			st.TurnEdits++
		}
		if c.Failed {
			f := hash("fail", tool, c.Shape)
			if _, ok := st.Fails[f]; ok || len(st.Fails) < maxKeys {
				st.Fails[f]++
			}
			if st.Fails[f] >= FailThreshold && st.nudgeOnce("f"+f) {
				st.queue(pending{Kind: kindFail, Tool: tool, Count: st.Fails[f]}, maxPending)
			}
		}
		in := hash("call", tool, c.Input)
		if in == st.Last {
			st.Repeat++
		} else {
			st.Last, st.Repeat = in, 1
		}
		if st.Repeat >= LoopThreshold && st.nudgeOnce("l"+in) {
			st.queue(pending{Kind: kindLoop, Tool: tool, Count: st.Repeat}, maxPending)
		}
		if (st.TurnCalls >= BigTurnCalls || st.TurnEdits >= BigTurnEdits) && st.nudgeOnce("bigturn") {
			st.queue(pending{Kind: kindBigTurn, Count: st.TurnCalls}, maxPending)
		}
	}
}

func (st *state) nudgeOnce(key string) bool {
	if st.Nudged == nil {
		st.Nudged = map[string]bool{}
	}
	if st.Nudged[key] || len(st.Nudged) >= maxKeys {
		return false
	}
	st.Nudged[key] = true
	return true
}

func (st *state) queue(n pending, limit int) {
	if len(st.Pending) < limit {
		st.Pending = append(st.Pending, n)
	}
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

var spaces = regexp.MustCompile(`\s+`)

func normalize(s string) string {
	return spaces.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), " ")
}

var toolChars = regexp.MustCompile(`[^A-Za-z0-9_.:/-]`)

func toolLabel(tool string) string {
	t := toolChars.ReplaceAllString(strings.TrimSpace(tool), "")
	if len(t) > 48 {
		t = t[:48]
	}
	return t
}

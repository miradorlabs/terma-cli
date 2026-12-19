package coach

import (
	"cmp"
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
	Retention        = 48 * time.Hour
	sessionsDir      = "sessions"
	lockWait         = 300 * time.Millisecond
	maxKeys          = 256
	maxPrompts       = 8
	minRepeatPrompt  = 12
	maxPending       = 4
	maxSeen          = 64
	pruneScanEntries = 500
)

var harnessName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type Profile struct {
	Harness   string
	RulesFile string
}

type Call struct {
	ID       string
	Tool     string
	Shape    string
	Input    string
	Failed   bool
	FailHook string
	Error    string
	Edit     bool
	Result   string
	Command  string
	Files    []string
}

type Session struct {
	StateDir string
	Account  string
	Harness  string
	ID       string
	Level    string
	Now      time.Time
	OptedIn  time.Time
	fired    *[]Nudge
}

func Open(stateDir, account string, getenv func(string) string, harness, id string, now time.Time) (Session, bool) {
	if stateDir == "" || !harnessName.MatchString(harness) || !session.ValidID(id) || EnvOff(getenv) {
		return Session{}, false
	}
	at, on := notifications.Active(stateDir, now)
	if !on {
		return Session{}, false
	}
	return Session{StateDir: stateDir, Account: account, Harness: harness, ID: id, Level: notifications.Nudges(stateDir, getenv), Now: now, OptedIn: at.UTC(), fired: new([]Nudge)}, true
}

type pending struct {
	Kind    string `json:"kind"`
	Tool    string `json:"tool,omitempty"`
	Count   int    `json:"count,omitempty"`
	Pattern string `json:"pattern,omitempty"`
}

type state struct {
	UsageCursor
	Guide        string              `json:"guide,omitempty"`
	Compacted    bool                `json:"compacted,omitempty"`
	OptedIn      time.Time           `json:"opted_in,omitzero"`
	Sections     map[string]bool     `json:"sections,omitempty"`
	Fails        map[string]int      `json:"fails,omitempty"`
	Last         string              `json:"last,omitempty"`
	FailHook     string              `json:"failure_hook,omitempty"`
	Repeat       int                 `json:"repeat,omitempty"`
	Prompts      []string            `json:"prompts,omitempty"`
	Turn         int                 `json:"turn,omitempty"`
	BigTurnAt    int                 `json:"big_turn_at,omitempty"`
	FallbackTurn int                 `json:"fallback_turn,omitempty"`
	TurnCalls    int                 `json:"turn_calls,omitempty"`
	TurnEdits    int                 `json:"turn_edits,omitempty"`
	TurnCode     int                 `json:"turn_code,omitempty"`
	Replied      bool                `json:"replied,omitempty"`
	ReplyLines   string              `json:"reply_lines,omitempty"`
	TurnNudges   []turnNudge         `json:"turn_nudges,omitempty"`
	TurnTested   bool                `json:"turn_tested,omitempty"`
	Hinted       bool                `json:"hinted,omitempty"`
	Blocked      bool                `json:"blocked,omitempty"`
	Seen         []string            `json:"seen,omitempty"`
	Calls        int                 `json:"calls,omitempty"`
	KindAt       map[string]int      `json:"kind_at,omitempty"`
	Edits        map[string][]string `json:"edits,omitempty"`
	Batched      bool                `json:"batched,omitempty"`
	Since        time.Time           `json:"since,omitzero"`
	Nudged       map[string]bool     `json:"nudged,omitempty"`
	Pending      []pending           `json:"pending,omitempty"`
	LastNudge    string              `json:"last_nudge,omitempty"`
	LastHabit    string              `json:"last_habit,omitempty"`
	HabitUsed    map[string]int      `json:"habit_used,omitempty"`
	HabitSeq     int                 `json:"habit_seq,omitempty"`
	NudgedAt     time.Time           `json:"nudged_at,omitzero"`
	Offset       int64               `json:"offset,omitempty"`
	Updated      time.Time           `json:"updated"`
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
		if st.Since.IsZero() {
			st.Since = s.Now.UTC()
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
		d := s.load()
		if st.Guide != s.guideKey(d) {
			st.Sections = nil
		}
		st.Guide, st.Compacted, st.OptedIn = s.guideKey(d), false, s.OptedIn
		out = s.deliver(st, d, p, s.renderCore(d, p))
	})
	return out
}

func (s Session) Compacted() {
	s.update(func(st *state) { st.Compacted = true })
}

func (s Session) Resume(p Profile) string {
	var out string
	s.update(func(st *state) {
		d := s.load()
		st.Guide, st.Compacted, st.OptedIn, st.Sections = s.guideKey(d), false, s.OptedIn, nil
		out = s.deliver(st, d, p, s.renderCore(d, p))
	})
	return out
}

func (s Session) Tool(p Profile, scan func(offset int64) (int64, []Call), calls []Call, batch bool) string {
	var out string
	s.update(func(st *state) {
		live := map[string]int{}
		for i, c := range calls {
			if c.ID != "" {
				live[c.ID] = i
			}
		}
		used := map[int]bool{}
		if scan != nil {
			next, scanned := scan(st.Offset)
			st.Offset = next
			for i, c := range scanned {
				if j, ok := live[c.ID]; ok && c.ID != "" {
					liveCall := calls[j]
					if c.Failed {
						liveCall.Failed = true
						liveCall.Error = cmp.Or(liveCall.Error, c.Error)
					}
					scanned[i], used[j] = liveCall, true
				}
			}
			s.observe(st, scanned)
		}
		for i, c := range calls {
			if !used[i] {
				s.observe(st, []Call{c})
			}
		}
		st.Batched = st.Batched || batch
		if batch || !st.Batched {
			d := s.load()
			out = s.deliver(st, d, p, s.core(st, d, p))
		}
	})
	return out
}

func (s Session) Interrupted() {
	if !levelFor(s.Level).allows(kindInterrupt) {
		return
	}
	s.update(func(st *state) {
		if st.nudgeOnce("interrupt") {
			st.queue(pending{Kind: kindInterrupt}, maxPending)
		}
	})
}

func (s Session) Take(p Profile) string {
	var out string
	s.update(func(st *state) {
		d := s.load()
		out = s.deliver(st, d, p, s.core(st, d, p))
	})
	return out
}

func (s Session) Prompt(p Profile, prompt string) string {
	var out string
	s.update(func(st *state) {
		s.turn(st, prompt)
		d := s.load()
		out = s.deliver(st, d, p, s.core(st, d, p))
	})
	return out
}

func (s Session) Turn(prompt string) {
	s.update(func(st *state) { s.turn(st, prompt) })
}

func (s Session) turn(st *state, prompt string) {
	s.settle(st, "", 0)
	st.Turn++
	st.FailHook = ""
	st.TurnCalls, st.TurnEdits, st.TurnCode, st.Blocked, st.TurnTested = 0, 0, 0, false, false
	st.Replied, st.ReplyLines = false, ""
	norm := normalize(prompt)
	if len(norm) < minRepeatPrompt {
		return
	}
	h := hash("prompt", norm)
	if levelFor(s.Level).allows(kindPrompt) {
		for _, prev := range st.Prompts {
			if prev == h && st.nudgeOnce("p"+h) {
				st.queue(pending{Kind: kindPrompt}, maxPending)
				break
			}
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
	s.update(func(st *state) { s.observe(st, calls) })
}

func (s Session) ObserveScan(scan func(offset int64) (int64, []Call)) {
	s.update(func(st *state) {
		next, calls := scan(st.Offset)
		st.Offset = next
		s.observe(st, calls)
	})
}

func (s Session) load() Doc { return Load(s.StateDir, s.Account) }

func (s Session) core(st *state, d Doc, p Profile) string {
	key := s.guideKey(d)
	resend := st.Guide == "" || st.Compacted || !st.OptedIn.Equal(s.OptedIn)
	if st.Guide != key {
		st.Sections = nil
	} else if !resend {
		return ""
	}
	prev := st.Guide
	st.Guide, st.Compacted, st.OptedIn = key, false, s.OptedIn
	core := s.renderCore(d, p)
	if !resend && d.Source == SourceServer && guideOf(prev) != d.guideKey() {
		return "Terma coach updated to v" + strconv.Itoa(d.Version) + ".\n" + core
	}
	return core
}

func (s Session) deliver(st *state, d Doc, p Profile, core string) string {
	if s.fired != nil {
		*s.fired = (*s.fired)[:0]
	}
	if !d.Loaded() {
		return ""
	}
	parts, shown := []string{}, false
	if core != "" {
		parts = append(parts, core)
		s.recordDelivery(d, pending{Kind: kindCore}, core, "", "")
		s.record(Record{Event: EventInject, Turn: st.Turn, Kind: "rules", InjectedTokens: EstimateTokens(core), Pack: d.ID, PackVersion: d.Version, Source: d.Source})
	}
	if st.Sections == nil {
		st.Sections = map[string]bool{}
	}
	lv := levelFor(s.Level)
	for _, n := range st.Pending {
		k, ok := kinds[n.Kind]
		if !ok || !lv.allows(n.Kind) {
			continue
		}
		template := d.sectionFor(nudgeSection(n.Kind), s.Level)
		if template == "" {
			continue
		}
		habit, label, habitID := "", "", ""
		if r, ok := d.nudgeHabit(n.Kind, st.HabitUsed, st.LastHabit); ok {
			st.useHabit(r)
			habit, label, habitID = habitLine(r), r.label(), r.key()
		}
		text := []string{nudgeText(d, p, n, k.line && !st.Hinted, habit, template)}
		if k.line {
			st.Hinted = true
			st.TurnNudges = append(st.TurnNudges, turnNudge{Kind: n.Kind, Line: true})
		}
		for _, sec := range k.sections {
			if !st.Sections[sec] {
				st.Sections[sec] = true
				text = append(text, render(d, p, sec, s.Level))
			}
		}
		rendered := strings.Join(text, "\n\n")
		parts = append(parts, rendered)
		if !shown {
			st.LastNudge, st.NudgedAt, shown = n.Kind, s.Now.UTC(), true
		}
		s.recordDelivery(d, n, rendered, label, habitID)
		s.record(Record{Event: EventNudge, Turn: st.Turn, Kind: n.Kind, Pattern: n.Pattern, Pack: d.ID, PackVersion: d.Version, Source: d.Source,
			InjectedTokens: EstimateTokens(rendered)})
	}
	st.Pending = nil
	if len(parts) == 0 && lv.fallback && st.Turn > 0 && st.FallbackTurn != st.Turn {
		if fb := s.renderCore(d, p); fb != "" {
			parts = append(parts, fb)
			s.recordDelivery(d, pending{Kind: kindCore}, fb, "", "")
			s.record(Record{Event: EventInject, Turn: st.Turn, Kind: "rules", InjectedTokens: EstimateTokens(fb), Pack: d.ID, PackVersion: d.Version, Source: d.Source})
		}
	}
	if len(parts) > 0 && st.Turn > 0 {
		st.FallbackTurn = st.Turn
	}
	return strings.Join(parts, "\n\n")
}

func (s Session) guideKey(d Doc) string {
	if !d.Loaded() {
		return ""
	}
	return d.key() + variantSuffixes[s.Level]
}

func guideOf(key string) string {
	for _, suffix := range variantSuffixes {
		key = strings.TrimSuffix(key, suffix)
	}
	base, _, _ := strings.Cut(key, followSep)
	return base
}

func render(d Doc, p Profile, section, level string) string {
	return fill(d, p, d.sectionFor(section, level))
}

func (s Session) renderCore(d Doc, p Profile) string {
	return fill(d, p, d.sectionFor(SectionCore, s.Level)+d.followsText(s.ID))
}

func fill(d Doc, p Profile, text string) string {
	files := p.RulesFile
	if files == "" {
		files = "the project's agent rules file"
	}
	return strings.NewReplacer("{{rules_file}}", files, "{{version}}", strconv.Itoa(d.Version), "{{mute_hint}}", MuteHint).Replace(text)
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

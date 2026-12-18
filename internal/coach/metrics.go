package coach

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	EventNudge     = "nudge"
	EventOutcome   = "outcome"
	EventCommand   = "command"
	EventRecur     = "recur"
	EventInject    = "inject"
	EventUsage     = "usage"
	EventBackstop  = "backstop"
	EventHabit     = "habit"
	metricsFile    = "metrics.jsonl"
	maxMetricsSize = 8 << 20
	MuteWindow     = 30 * time.Minute
)

type Record struct {
	Event       string    `json:"event"`
	At          time.Time `json:"at"`
	Harness     string    `json:"harness,omitempty"`
	Turn        int       `json:"turn,omitempty"`
	Session     string    `json:"session,omitempty"`
	Kind        string    `json:"kind,omitempty"`
	Pattern     string    `json:"pattern,omitempty"`
	Author      string    `json:"author,omitempty"`
	Habit       string    `json:"habit,omitempty"`
	Pack        string    `json:"pack,omitempty"`
	PackVersion int       `json:"pack_version,omitempty"`
	Source      string    `json:"source,omitempty"`
	Emitted     *bool     `json:"emitted,omitempty"`
	Verb        string    `json:"verb,omitempty"`

	InjectedTokens int    `json:"injected_tokens_est,omitempty"`
	EmittedTokens  int    `json:"emitted_tokens_est,omitempty"`
	BackstopTurn   *Usage `json:"backstop_turn_tokens,omitempty"`
	Usage          *Usage `json:"usage,omitempty"`
}

type Usage struct {
	Calls         int `json:"calls"`
	Input         int `json:"input"`
	Output        int `json:"output"`
	CacheRead     int `json:"cache_read"`
	CacheCreation int `json:"cache_creation"`
}

func (u Usage) Total() int { return u.Input + u.Output + u.CacheRead + u.CacheCreation }

func (u *Usage) Add(o Usage) {
	u.Calls += o.Calls
	u.Input += o.Input
	u.Output += o.Output
	u.CacheRead += o.CacheRead
	u.CacheCreation += o.CacheCreation
}

func EstimateTokens(text string) int {
	n := utf8.RuneCountInString(text)
	return (n + 3) / 4
}

func MetricsPath(stateDir string) string { return filepath.Join(stateDir, DirName, metricsFile) }

func appendRecord(stateDir string, r Record) {
	if stateDir == "" {
		return
	}
	path := MetricsPath(stateDir)
	if info, err := os.Stat(path); err == nil && info.Size() > maxMetricsSize {
		return
	}
	line, err := json.Marshal(r)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

func (s Session) record(r Record) {
	r.At, r.Harness, r.Session = s.Now.UTC(), s.Harness, s.ID
	appendRecord(s.StateDir, r)
}

func RecordCommand(stateDir, harness, sessionID, verb string, now time.Time) {
	appendRecord(stateDir, Record{Event: EventCommand, At: now.UTC(), Harness: harness, Session: sessionID, Verb: verb})
}

func ReadRecords(stateDir string) []Record {
	f, err := os.Open(MetricsPath(stateDir))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	var out []Record
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Event != "" {
			out = append(out, r)
		}
	}
	return out
}

type KindStats struct {
	Kind      string
	Nudges    int
	Settled   int
	Emitted   int
	Silenced  int
	Watched   int
	Helped    int
	Injected  int
	Carryover int
	EmitTok   int
	Measured  int
}

type HabitStats struct {
	Author   string
	Habit    string
	Used     int
	Silenced int
	Tokens   int
}

type TokenStats struct {
	Habits        []HabitStats
	Sessions      int
	Injected      int
	Emitted       int
	Carryover     int
	Backstop      Usage
	SessionTotal  int
	SessionCoach  int
	SessionHelped int
}

func (t TokenStats) Coach() int { return t.Injected + t.Emitted + t.Carryover + t.Backstop.Total() }

func sessionKey(r Record) string { return r.Harness + "|" + r.Session }

func Summarize(records []Record) ([]KindStats, TokenStats) {
	by := map[string]*KindStats{}
	get := func(k string) *KindStats {
		if by[k] == nil {
			by[k] = &KindStats{Kind: k}
		}
		return by[k]
	}
	var mutes []Record
	recurred := map[string]bool{}
	usage := map[string][]Record{}
	var tok TokenStats
	for _, r := range records {
		switch r.Event {
		case EventCommand:
			if r.Verb == "off" || r.Verb == "snooze" {
				mutes = append(mutes, r)
			}
		case EventRecur:
			recurred[sessionKey(r)+"|"+r.Kind+"|"+r.Pattern] = true
		case EventUsage:
			if r.Usage != nil {
				usage[sessionKey(r)] = append(usage[sessionKey(r)], r)
				tok.SessionTotal += r.Usage.Total()
			}
		}
	}
	callsAfter := func(r Record) int {
		n := 0
		for _, u := range usage[sessionKey(r)] {
			if u.Turn > r.Turn && u.At.After(r.At) {
				n += u.Usage.Calls
			}
		}
		return n
	}
	for _, r := range records {
		measured := len(usage[sessionKey(r)]) > 0
		before := tok.Coach()
		carry := r.InjectedTokens * callsAfter(r)
		switch r.Event {
		case EventInject:
			tok.Injected += r.InjectedTokens
			tok.Carryover += carry
		case EventNudge:
			k := get(r.Kind)
			k.Nudges++
			k.Injected += r.InjectedTokens
			k.Carryover += carry
			if r.InjectedTokens > 0 {
				k.Measured++
			}
			tok.Injected += r.InjectedTokens
			tok.Carryover += carry
			if silenced(r, mutes) {
				k.Silenced++
			}
			if r.Pattern != "" {
				k.Watched++
				if !recurred[sessionKey(r)+"|"+r.Kind+"|"+r.Pattern] {
					k.Helped++
					if measured {
						tok.SessionHelped++
					}
				}
			}
		case EventOutcome:
			k := get(r.Kind)
			k.Settled++
			if r.Emitted != nil && *r.Emitted {
				k.Emitted++
			}
			k.EmitTok += r.EmittedTokens
			tok.Emitted += r.EmittedTokens
		case EventBackstop:
			if r.BackstopTurn != nil {
				tok.Backstop.Add(*r.BackstopTurn)
			}
		}
		if measured {
			tok.SessionCoach += tok.Coach() - before
		}
	}
	tok.Sessions = len(usage)
	habits := map[string]*HabitStats{}
	for _, r := range records {
		if r.Event != EventHabit || r.Author == "" {
			continue
		}
		key := r.Author + "\x00" + r.Habit
		if habits[key] == nil {
			habits[key] = &HabitStats{Author: r.Author, Habit: r.Habit}
		}
		h := habits[key]
		h.Used++
		h.Tokens += r.EmittedTokens
		if silenced(r, mutes) {
			h.Silenced++
		}
	}
	for _, h := range habits {
		tok.Habits = append(tok.Habits, *h)
	}
	sort.Slice(tok.Habits, func(i, j int) bool {
		a, b := tok.Habits[i], tok.Habits[j]
		if a.Author != b.Author {
			return a.Author < b.Author
		}
		return a.Habit < b.Habit
	})
	out := make([]KindStats, 0, len(by))
	for _, k := range by {
		out = append(out, *k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out, tok
}

func silenced(n Record, mutes []Record) bool {
	for _, m := range mutes {
		if m.At.Before(n.At) {
			continue
		}
		if (m.Session != "" && m.Session == n.Session && m.Harness == n.Harness) || m.At.Sub(n.At) <= MuteWindow {
			return true
		}
	}
	return false
}

func FormatStats(stats []KindStats, tok TokenStats) string {
	if len(stats) == 0 && tok.Coach() == 0 {
		return "No Terma coach nudges recorded yet."
	}
	var b strings.Builder
	b.WriteString("Terma coach, from this machine's local log. Token figures marked ~ are estimates (characters / 4).\n\n")
	b.WriteString("kind       nudges  emitted          snoozed/off      helped           ~tokens/nudge\n")
	for _, k := range stats {
		fmt.Fprintf(&b, "%-10s %6d  %-16s %-16s %-16s %s\n", k.Kind, k.Nudges, rate(k.Emitted, k.Settled), rate(k.Silenced, k.Nudges), rate(k.Helped, k.Watched), per(k.Injected+k.Carryover+k.EmitTok, k.Measured))
	}
	if len(tok.Habits) > 0 {
		b.WriteString("\nhabits used in replies     used  snoozed/off after  ~tokens\n")
		author := ""
		for _, h := range tok.Habits {
			if h.Author != author {
				author = h.Author
				fmt.Fprintf(&b, "@%s\n", author)
			}
			fmt.Fprintf(&b, "  %-24s %4d  %-18s ~%d\n", cmp.Or(h.Habit, "(other)"), h.Used, rate(h.Silenced, h.Used), h.Tokens)
		}
	}
	b.WriteString("\ntokens\n")
	fmt.Fprintf(&b, "  ~injected %d, ~written in replies %d, ~carried in later turns %d, backstop turns %d (from usage)\n", tok.Injected, tok.Emitted, tok.Carryover, tok.Backstop.Total())
	fmt.Fprintf(&b, "  ~coach tokens per session: %s over %d sessions with usage\n", per(tok.SessionCoach, tok.Sessions), tok.Sessions)
	share := "-"
	if tok.SessionTotal > 0 {
		share = fmt.Sprintf("~%.1f%%", float64(tok.SessionCoach)*100/float64(tok.SessionTotal))
	}
	fmt.Fprintf(&b, "  ~coach share of session tokens: %s (main-thread usage %d)\n", share, tok.SessionTotal)
	fmt.Fprintf(&b, "  ~tokens per helped nudge: %s", per(tok.SessionCoach, tok.SessionHelped))
	return b.String()
}

func per(n, of int) string {
	if of == 0 {
		return "-"
	}
	return fmt.Sprintf("~%d", n/of)
}

func rate(n, of int) string {
	if of == 0 {
		return "-"
	}
	return fmt.Sprintf("%d%% (%d/%d)", n*100/of, n, of)
}

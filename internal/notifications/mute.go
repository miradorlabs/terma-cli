package notifications

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	MuteEnv  = "TERMA_NOTIFICATIONS"
	MuteHint = "Not useful? Type `terma snooze` (until tomorrow) or `terma off`."
	muteFile = "mute"
)

type Mute struct {
	SetAt   time.Time `json:"set_at"`
	Until   time.Time `json:"until,omitzero"`
	Forever bool      `json:"forever,omitempty"`
}

func (m Mute) Active(now time.Time) bool { return m.Forever || now.Before(m.Until) }

func (m Mute) covers(t time.Time) bool {
	return !m.SetAt.IsZero() && !t.Before(m.SetAt) && (m.Forever || t.Before(m.Until))
}

func mutePath(stateDir string) string { return filepath.Join(Dir(stateDir), muteFile) }

func ReadMute(stateDir string) Mute {
	var m Mute
	if !read(mutePath(stateDir), &m) {
		return Mute{}
	}
	return m
}

func EnvMuted(getenv func(string) string) bool {
	return getenv != nil && strings.EqualFold(strings.TrimSpace(getenv(MuteEnv)), "off")
}

type Form string

const (
	InAgent Form = "terma"
	InShell Form = "terma notifications"
)

func (f Form) cmd(verb string) string { return "`" + string(f) + " " + verb + "`" }

type Command struct {
	Verb   string
	Snooze string
}

var snoozes = map[string]bool{"1h": true, "today": true, "1w": true}

func ParseCommand(prompt string) (Command, bool) {
	f := strings.Fields(strings.ToLower(prompt))
	if len(f) < 2 || f[0] != "terma" {
		return Command{}, false
	}
	switch {
	case len(f) == 2 && (f[1] == "off" || f[1] == "on" || f[1] == "status"):
		return Command{Verb: f[1]}, true
	case f[1] == "snooze" && len(f) == 2:
		return Command{Verb: "snooze", Snooze: "today"}, true
	case f[1] == "snooze" && len(f) == 3 && snoozes[f[2]]:
		return Command{Verb: "snooze", Snooze: f[2]}, true
	}
	return Command{}, false
}

func CommandNote(msg string) string {
	return "The person's message just above is a Terma command, and Terma has already handled it: \"" + msg + "\" Reply to that message with only that line. This applies to that one message only."
}

func (c Command) Run(stateDir string, now time.Time, envOff bool, f Form) (string, error) {
	m := ReadMute(stateDir)
	start := now
	if m.Active(now) && !m.SetAt.IsZero() {
		start = m.SetAt
	}
	var msg string
	switch c.Verb {
	case "status":
		return status(m, now, envOff, f), nil
	case "off":
		m, msg = Mute{SetAt: start, Forever: true}, "Terma notifications are off. If you ever want them back, type "+f.cmd("on")+"."
	case "snooze":
		until := snoozeUntil(c.Snooze, now)
		m, msg = Mute{SetAt: start, Until: until}, "Terma notifications muted until "+until.Format("Mon Jan 2 15:04")+". Type "+f.cmd("on")+" to resume sooner."
	case "on":
		msg = "Terma notifications are on."
		if m.Active(now) {
			m.Forever, m.Until = false, now
		} else {
			return msg + envNote(envOff), nil
		}
	default:
		return "", fmt.Errorf("unknown notifications command %q", c.Verb)
	}
	if err := write(mutePath(stateDir), m); err != nil {
		return "", fmt.Errorf("save the Terma notifications setting: %w", err)
	}
	return msg + envNote(envOff), nil
}

func snoozeUntil(d string, now time.Time) time.Time {
	switch d {
	case "1h":
		return now.Add(time.Hour)
	case "1w":
		return now.AddDate(0, 0, 7)
	}
	y, mo, day := now.Date()
	return time.Date(y, mo, day+1, 0, 0, 0, 0, now.Location())
}

func status(m Mute, now time.Time, envOff bool, f Form) string {
	switch {
	case envOff:
		return "Terma notifications are off: " + MuteEnv + "=off is set. Remove it to turn them back on."
	case m.Forever:
		return "Terma notifications are off. If you ever want them back, type " + f.cmd("on") + "."
	case m.Active(now):
		return "Terma notifications are muted until " + m.Until.In(now.Location()).Format("Mon Jan 2 15:04") + ". Type " + f.cmd("on") + " to resume sooner."
	}
	return "Terma notifications are on. To mute them, type " + f.cmd("snooze") + " (until tomorrow) or " + f.cmd("off") + "."
}

func envNote(envOff bool) string {
	if !envOff {
		return ""
	}
	return " " + MuteEnv + "=off is set here, so they stay off until it is removed."
}

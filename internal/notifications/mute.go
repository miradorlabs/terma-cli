package notifications

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	MuteEnv        = "TERMA_NOTIFICATIONS"
	CoachEnv       = "TERMA_COACH"
	NudgesEnv      = "TERMA_COACH_NUDGES"
	NudgesGuide    = "guide"
	NudgesBalanced = "balanced"
	NudgesQuiet    = "quiet"
	MuteHint       = "Not useful? Type `terma snooze` (until tomorrow) or `terma off`."
	Welcome        = "New (experimental): the Terma coach adds short coaching lines to your agent's replies. Type `terma snooze` (until tomorrow) to pause it, `terma off` to turn it off, or `terma status`."
	muteFile       = "mute"
	welcomeFile    = "welcomed"
	enabledFile    = "enabled"
	nudgesFile     = "nudges"
)

type nudgesSetting struct {
	Level string `json:"level"`
}

func nudgesPath(stateDir string) string { return filepath.Join(Dir(stateDir), nudgesFile) }

func parseNudges(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case NudgesGuide, "high":
		return NudgesGuide, true
	case NudgesBalanced, "medium":
		return NudgesBalanced, true
	case NudgesQuiet, "low":
		return NudgesQuiet, true
	}
	return "", false
}

func NudgesLabel(level string) string {
	lv, _ := parseNudges(level)
	switch lv {
	case NudgesGuide:
		return "Guide me"
	case NudgesQuiet:
		return "Quiet"
	default:
		return "Balanced"
	}
}

func NudgesOverride(getenv func(string) string) (string, bool) {
	if getenv == nil {
		return "", false
	}
	return parseNudges(getenv(NudgesEnv))
}

func Nudges(stateDir string, getenv func(string) string) string {
	if lv, ok := NudgesOverride(getenv); ok {
		return lv
	}
	var s nudgesSetting
	if stateDir != "" && read(nudgesPath(stateDir), &s) {
		if lv, ok := parseNudges(s.Level); ok {
			return lv
		}
	}
	return NudgesBalanced
}

func SetNudges(stateDir, level string) error {
	lv, ok := parseNudges(level)
	if !ok {
		return fmt.Errorf("invalid nudges level %q: valid values are %s, %s, %s", level, NudgesGuide, NudgesBalanced, NudgesQuiet)
	}
	return write(nudgesPath(stateDir), nudgesSetting{Level: lv})
}

type optIn struct {
	At time.Time `json:"at"`
}

func enabledPath(stateDir string) string { return filepath.Join(Dir(stateDir), enabledFile) }

var ServerNotes = false

func OptedInAt(stateDir string) (time.Time, bool) {
	var o optIn
	if !read(enabledPath(stateDir), &o) {
		return time.Time{}, false
	}
	return o.At, true
}

func Active(stateDir string, now time.Time) (time.Time, bool) {
	at, ok := OptedInAt(stateDir)
	if !ok {
		return time.Time{}, false
	}
	m := ReadMute(stateDir)
	return at, !m.Forever && !m.Active(now)
}

func OptIn(stateDir string, now time.Time) error {
	return write(enabledPath(stateDir), optIn{At: now.UTC()})
}

func Enabled(stateDir string) bool {
	_, err := os.Stat(enabledPath(stateDir))
	return err == nil
}

func claimWelcome(stateDir string) bool {
	f, err := os.OpenFile(filepath.Join(Dir(stateDir), welcomeFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

type Mute struct {
	Until   time.Time `json:"until,omitzero"`
	Forever bool      `json:"forever,omitempty"`
}

func (m Mute) Active(now time.Time) bool { return m.Forever || now.Before(m.Until) }

func (m Mute) silenced(t time.Time) bool { return t.Before(m.Until) }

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

func CoachOffEnv(getenv func(string) string) string {
	if getenv == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(getenv(CoachEnv))) {
	case "off", "0", "false", "no":
		return CoachEnv
	}
	if EnvMuted(getenv) {
		return MuteEnv
	}
	return ""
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
	p := strings.Trim(strings.ToLower(strings.TrimSpace(prompt)), "`'\".!?, \t\r\n")
	f := strings.Fields(p)
	if len(f) < 2 || f[0] != "terma" {
		return Command{}, false
	}
	switch {
	case len(f) == 2 && (f[1] == "off" || f[1] == "stop" || f[1] == "mute"):
		return Command{Verb: "off"}, true
	case len(f) == 2 && (f[1] == "on" || f[1] == "status" || f[1] == "stats"):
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

func (c Command) Run(stateDir string, now time.Time, getenv func(string) string, f Form) (string, error) {
	envOff := CoachOffEnv(getenv)
	enabled := Enabled(stateDir)
	switch c.Verb {
	case "status":
		return status(stateDir, ReadMute(stateDir), enabled, now, envOff, getenv, f), nil
	case "stats":
		return "Run `terma stats` in a terminal to see the coach's numbers.", nil
	case "off":
		if err := os.Remove(enabledPath(stateDir)); err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("save the Terma coach setting: %w", err)
		}
		return "Terma coach is off. If you ever want it back, type " + f.cmd("on") + "." + envNote(envOff), nil
	case "snooze":
		if !enabled {
			return offNote(f), nil
		}
		until := snoozeUntil(c.Snooze, now)
		if err := write(mutePath(stateDir), Mute{Until: until}); err != nil {
			return "", fmt.Errorf("save the Terma coach setting: %w", err)
		}
		return "Terma coach paused until " + until.Format("Mon Jan 2 15:04") + ". Type " + f.cmd("on") + " to resume sooner." + envNote(envOff), nil
	case "on":
		if !enabled || ReadMute(stateDir).Active(now) {
			if err := write(mutePath(stateDir), Mute{Until: now}); err != nil {
				return "", fmt.Errorf("save the Terma coach setting: %w", err)
			}
		}
		if err := OptIn(stateDir, now); err != nil {
			return "", fmt.Errorf("save the Terma coach setting: %w", err)
		}
		return "Terma coach is on (experimental): short coaching lines in your agent's replies, from this machine only. Type " + f.cmd("snooze") + " (until tomorrow) to pause it or " + f.cmd("off") + " to turn it off." + envNote(envOff), nil
	}
	return "", fmt.Errorf("unknown notifications command %q", c.Verb)
}

func offNote(f Form) string {
	return "Terma coach is off (experimental). Type " + f.cmd("on") + " to turn it on."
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

func status(stateDir string, m Mute, enabled bool, now time.Time, envOff string, getenv func(string) string, f Form) string {
	switch {
	case !enabled || m.Forever:
		return offNote(f) + envNote(envOff)
	case envOff != "":
		return "Terma coach is off: " + envOff + "=off is set. Remove it to turn it back on."
	case m.Active(now):
		return "Terma coach is paused until " + m.Until.In(now.Location()).Format("Mon Jan 2 15:04") + ". Type " + f.cmd("on") + " to resume sooner."
	}
	return "Terma coach is on (experimental). To pause it, type " + f.cmd("snooze") + " (until tomorrow), or " + f.cmd("off") + " to turn it off. Nudges: " + NudgesLabel(Nudges(stateDir, getenv)) + "."
}

func envNote(envOff string) string {
	if envOff == "" {
		return ""
	}
	return " " + envOff + "=off is set here, so the coach stays off until it is removed."
}

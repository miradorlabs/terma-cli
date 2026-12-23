package notifications

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	MuteEnv     = "TERMA_NOTIFICATIONS"
	CoachEnv    = "TERMA_COACH"
	MuteHint    = "Type `terma coach` for coach options."
	Welcome     = "New (experimental): the Terma coach adds short coaching lines to your agent's replies. Type `terma coach` to see its options."
	muteFile    = "mute"
	welcomeFile = "welcomed"
	enabledFile = "enabled"
)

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

func DefaultOn(stateDir string, now time.Time) error {
	if stateDir == "" || Enabled(stateDir) || ReadMute(stateDir).Forever {
		return nil
	}
	return OptIn(stateDir, now)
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
	return ""
}

type Form string

const (
	InAgent Form = "agent"
	InShell Form = "shell"
)

type Command struct {
	Verb string
}

func ParseCommand(prompt string) (Command, bool) {
	p := strings.Trim(strings.ToLower(strings.TrimSpace(prompt)), "`'\".!?, \t\r\n")
	f := strings.Fields(p)
	if len(f) < 2 || f[0] != "terma" || f[1] != "coach" {
		return Command{}, false
	}
	switch {
	case len(f) == 2 || len(f) == 3 && f[2] == "help":
		return Command{Verb: "help"}, true
	case len(f) == 3 && (f[2] == "on" || f[2] == "off" || f[2] == "snooze"):
		return Command{Verb: f[2]}, true
	}
	return Command{}, false
}

func CommandNote(msg string) string {
	return "The person's message just above is a Terma command, and Terma has already handled it. Reply with exactly the text between the <<< and >>> markers, verbatim and as is, and nothing else: no other words and no Terma lines. This applies to that one message only.\n<<<\n" + msg + "\n>>>"
}

func (c Command) Run(stateDir string, now time.Time, getenv func(string) string, f Form) (string, error) {
	envOff := CoachOffEnv(getenv)
	enabled := Enabled(stateDir)
	switch c.Verb {
	case "help":
		return Menu(stateDir, now, getenv, f), nil
	case "off":
		if err := os.Remove(enabledPath(stateDir)); err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("save the Terma coach setting: %w", err)
		}
		if err := write(mutePath(stateDir), Mute{Forever: true}); err != nil {
			return "", fmt.Errorf("save the Terma coach setting: %w", err)
		}
		return "Terma coach is off. Type `terma coach on` to turn it back on." + envNote(envOff), nil
	case "snooze":
		if !enabled {
			return "Terma coach is off, so there is nothing to pause. Type `terma coach on` to turn it on.", nil
		}
		until := snoozeUntil(now)
		if err := write(mutePath(stateDir), Mute{Until: until}); err != nil {
			return "", fmt.Errorf("save the Terma coach setting: %w", err)
		}
		return "Terma coach paused until " + until.Format("Mon Jan 2 15:04") + ". Type `terma coach on` to resume sooner." + envNote(envOff), nil
	case "on":
		if !enabled || ReadMute(stateDir).Active(now) {
			if err := write(mutePath(stateDir), Mute{Until: now}); err != nil {
				return "", fmt.Errorf("save the Terma coach setting: %w", err)
			}
		}
		if err := OptIn(stateDir, now); err != nil {
			return "", fmt.Errorf("save the Terma coach setting: %w", err)
		}
		return "Terma coach is on (experimental). Type `terma coach` to see its options." + envNote(envOff), nil
	}
	return "", fmt.Errorf("unknown Terma coach command %q", c.Verb)
}

func snoozeUntil(now time.Time) time.Time {
	y, mo, day := now.Date()
	return time.Date(y, mo, day+1, 0, 0, 0, 0, now.Location())
}

func State(stateDir string, now time.Time, getenv func(string) string) string {
	m := ReadMute(stateDir)
	switch envOff := CoachOffEnv(getenv); {
	case envOff != "":
		return "off: " + envOff + "=off is set here, so the coach stays off until it is removed"
	case !Enabled(stateDir) || m.Forever:
		return "off"
	case m.Active(now):
		return "paused until " + m.Until.In(now.Location()).Format("Mon Jan 2 15:04")
	}
	return "on"
}

type menuRow struct{ cmd, does string }

func rows(f Form, rs []menuRow) string {
	var b strings.Builder
	for _, r := range rs {
		if f == InAgent {
			b.WriteString("- `" + r.cmd + "`: " + r.does + "\n")
		} else {
			fmt.Fprintf(&b, "  %-30s %s\n", r.cmd, r.does)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func Menu(stateDir string, now time.Time, getenv func(string) string, f Form) string {
	return "Terma coach is " + State(stateDir, now, getenv) + ".\n\n" + rows(f, []menuRow{
		{"terma coach on", "turn the coach on, or resume it"},
		{"terma coach snooze", "pause it until tomorrow"},
		{"terma coach off", "turn it off"},
		{"terma coach", "show this menu"},
	})
}

func envNote(envOff string) string {
	if envOff == "" {
		return ""
	}
	return " " + envOff + "=off is set here, so the coach stays off until it is removed."
}

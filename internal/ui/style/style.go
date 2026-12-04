package style

import (
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

type Palette struct {
	enabled     bool
	brand       string
	brandBright string
	brandMuted  string
}

func For(w io.Writer) Palette {
	if h, ok := w.(highlighter); ok {
		return h.p
	}
	f, ok := w.(*os.File)
	if !ok || !enabled(f) {
		return Palette{}
	}
	b, hi, muted := brandPalette()
	return Palette{enabled: true, brand: b, brandBright: hi, brandMuted: muted}
}

func Plain() Palette { return Palette{} }

func Terminal(w io.Writer) bool {
	if h, ok := w.(highlighter); ok {
		w = h.w
	}
	f, ok := w.(*os.File)
	if !ok || AgentMode() || os.Getenv("TERM") == "dumb" {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

func (p Palette) Enabled() bool { return p.enabled }

func enabled(f *os.File) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	if AgentMode() {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

var agentEnvVars = []string{
	"CLAUDECODE",
	"CLAUDE_CODE",
	"CURSOR_TRACE_ID",
	"CLINE_ACTIVE",
	"GITHUB_COPILOT_CLI",
	"AIDER_MODEL",
	"MUSE_SESSION_ID",
}

func AgentMode() bool {
	for _, key := range agentEnvVars {
		if os.Getenv(key) != "" {
			return true
		}
	}
	return false
}

const (
	brandTrueColor       = "\x1b[38;2;167;139;250m"
	brandBrightTrueColor = "\x1b[38;2;196;181;253m"
	brandMutedTrueColor  = "\x1b[38;2;88;72;138m"

	brand256       = "\x1b[38;5;141m"
	brandBright256 = "\x1b[38;5;183m"
	brandMuted256  = "\x1b[38;5;60m"

	brandBasic       = "\x1b[95m"
	brandBrightBasic = "\x1b[1;95m"
	brandMutedBasic  = "\x1b[2;35m"
)

func BrandSequence() string {
	if os.Getenv("NO_COLOR") != "" {
		return ""
	}
	return brandSequence()
}

const Reset = reset

func brandSequence() string {
	b, _, _ := brandPalette()
	return b
}

func brandPalette() (base, bright, muted string) {
	switch strings.ToLower(os.Getenv("COLORTERM")) {
	case "truecolor", "24bit":
		return brandTrueColor, brandBrightTrueColor, brandMutedTrueColor
	}
	termName := os.Getenv("TERM")
	if strings.Contains(termName, "256color") || strings.Contains(termName, "direct") || os.Getenv("COLORTERM") != "" {
		return brand256, brandBright256, brandMuted256
	}
	return brandBasic, brandBrightBasic, brandMutedBasic
}

const (
	reset  = "\x1b[0m"
	bold   = "\x1b[1m"
	dim    = "\x1b[2m"
	green  = "\x1b[32m"
	yellow = "\x1b[33m"
	red    = "\x1b[31m"
)

func (p Palette) wrap(seq, s string) string {
	if !p.enabled || s == "" {
		return s
	}
	return seq + s + reset
}

func (p Palette) Brand(s string) string { return p.wrap(p.brand, s) }

func (p Palette) BrandBright(s string) string { return p.wrap(p.brandBright, s) }

func (p Palette) BrandMuted(s string) string { return p.wrap(p.brandMuted, s) }

func (p Palette) Bold(s string) string { return p.wrap(bold, s) }

func (p Palette) Dim(s string) string { return p.wrap(dim, s) }

func (p Palette) OK(s string) string { return p.wrap(green, s) }

func (p Palette) Warn(s string) string { return p.wrap(yellow, s) }

func (p Palette) Fail(s string) string { return p.wrap(red+bold, s) }

func (p Palette) Command(s string) string { return p.wrap(bold+p.brand, s) }

var quoted = regexp.MustCompile("`([^`\n]+)`")

func (p Palette) Commands(s string) string {
	if !p.enabled {
		return s
	}
	return quoted.ReplaceAllStringFunc(s, func(m string) string { return p.Command(m[1 : len(m)-1]) })
}

func Highlight(w io.Writer) io.Writer {
	p := For(w)
	if !p.enabled {
		return w
	}
	return highlighter{w: w, p: p}
}

type highlighter struct {
	w io.Writer
	p Palette
}

func (h highlighter) Write(b []byte) (int, error) {
	if _, err := io.WriteString(h.w, h.p.Commands(string(b))); err != nil {
		return 0, err
	}
	return len(b), nil
}

func logoLines(p Palette) (lines []string, width int) {
	tile := []string{"▄████▄", "██████", "▀████▀"}
	const gap = "  "
	for _, row := range tile {
		lines = append(lines, p.Brand(row)+gap+p.Dim(p.Brand(row)))
	}
	width = 2*utf8.RuneCountInString(tile[0]) + len(gap)
	lines = append(lines, strings.Repeat(" ", width))
	for _, row := range tile {
		lines = append(lines, p.Dim(p.Brand(row))+gap+p.Brand(row))
	}
	return lines, width
}

func Header(p Palette, info []string) string {
	lines, w := logoLines(p)
	widest := 0
	for _, s := range info {
		if n := visibleWidth(s); n > widest {
			widest = n
		}
	}
	cols := terminalCols()
	sideBySide := cols <= 0 || cols >= 2+w+3+widest

	var b strings.Builder
	b.WriteByte('\n')
	if sideBySide {
		start := max((len(lines)-len(info))/2, 0)
		for r, l := range lines {
			b.WriteString("  ")
			b.WriteString(l)
			if i := r - start; i >= 0 && i < len(info) && info[i] != "" {
				b.WriteString("   ")
				b.WriteString(info[i])
			}
			b.WriteByte('\n')
		}
		return b.String()
	}
	for _, l := range lines {
		b.WriteString("  ")
		b.WriteString(strings.TrimRight(l, " "))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	for _, s := range info {
		if s != "" {
			b.WriteString("  ")
			b.WriteString(s)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

var ansiSGR = regexp.MustCompile("\x1b\\[[0-9;]*m")

func visibleWidth(s string) int {
	return utf8.RuneCountInString(ansiSGR.ReplaceAllString(s, ""))
}

func terminalCols() int {
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		return w
	}
	return 0
}

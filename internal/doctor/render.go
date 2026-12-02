package doctor

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

type Section struct {
	Title    string
	Lines    []Line
	Footnote string
}

type Line struct {
	Mark  Mark
	Key   string
	Text  string
	Note  string
	Depth int
	Quiet bool
}

type Mark int

const (
	NoMark Mark = iota
	MarkOK
	MarkWarn
	MarkFail
	MarkSkip
)

func markOf(s Status) Mark {
	switch s {
	case Pass:
		return MarkOK
	case Warn:
		return MarkWarn
	case Fail:
		return MarkFail
	}
	return MarkSkip
}

const NameWidth = 24

const keyWidth = 12

type Printer struct {
	W       io.Writer
	P       style.Palette
	Cols    int
	started bool
}

func NewPrinter(w io.Writer) *Printer {
	return &Printer{W: w, P: style.For(w), Cols: style.Columns(w)}
}

func (pr *Printer) glyph(m Mark) string {
	switch m {
	case MarkOK:
		return pr.P.OK("✓")
	case MarkWarn:
		return pr.P.Warn("!")
	case MarkFail:
		return pr.P.Fail("✗")
	case MarkSkip:
		return pr.P.Dim("–")
	}
	return " "
}

func (pr *Printer) Title(t string) {
	if pr.started {
		fmt.Fprintln(pr.W)
	}
	pr.started = true
	fmt.Fprintln(pr.W, pr.P.Bold(t))
}

func (pr *Printer) Sections(ss []Section) {
	for _, s := range ss {
		pr.Title(s.Title)
		for _, l := range s.Lines {
			pr.Line(l)
		}
		if s.Footnote != "" {
			for f := range strings.SplitSeq(s.Footnote, "\n") {
				pr.block("    ", "    ", f, pr.P.Dim)
			}
		}
	}
}

func (pr *Printer) Line(l Line) {
	lead := "  " + pr.glyph(l.Mark) + " " + strings.Repeat("   ", l.Depth)
	if l.Depth > 0 && l.Mark != NoMark {
		lead = strings.Repeat(" ", 2+3*l.Depth) + pr.glyph(l.Mark) + " "
	}
	hang := strings.Repeat(" ", 4+3*l.Depth)
	if l.Key != "" {
		lead += pr.P.Dim(pad(l.Key, keyWidth)) + " "
		hang += strings.Repeat(" ", keyWidth+1)
	}
	if l.Quiet {
		pr.block(lead, hang, l.Text, pr.P.Dim)
		return
	}
	pr.wrapped(lead, hang, l.Text, l.Note)
}

func (pr *Printer) Check(c Check) {
	pr.started = true
	lead := "  " + pr.glyph(markOf(c.Status)) + " " + pad(c.Name, NameWidth) + "  "
	hang := strings.Repeat(" ", 4+NameWidth+2)
	detail := pr.P.Commands
	if c.Status == Skip {
		detail = pr.P.Dim
	}
	lines := style.Wrap(c.Detail, pr.width(hang))
	fmt.Fprintln(pr.W, lead+detail(lines[0]))
	for _, l := range lines[1:] {
		fmt.Fprintln(pr.W, hang+detail(l))
	}
	if c.Status == Skip && c.Fix != "" {
		pr.block(hang, hang, "→ "+c.Fix, pr.P.Dim)
	}
}

func (pr *Printer) Summary(r Report) {
	type action struct {
		fix   string
		mark  Mark
		names []string
	}
	var actions []*action
	skipped := false
	for _, c := range r.Checks {
		if c.Status == Skip && (c.Key == KeyBackend || c.Key == KeyProject) {
			skipped = true
		}
		if c.Status == Pass || c.Status == Skip {
			continue
		}
		fix := strings.TrimSpace(c.Fix)
		if fix == "" {
			fix = strings.TrimSpace(c.Detail)
		}
		i := slices.IndexFunc(actions, func(a *action) bool { return a.fix == fix })
		if i < 0 {
			actions = append(actions, &action{fix: fix})
			i = len(actions) - 1
		}
		a := actions[i]
		a.mark = max(a.mark, markOf(c.Status))
		if c.Name != "" && !slices.Contains(a.names, c.Name) {
			a.names = append(a.names, c.Name)
		}
	}
	if len(actions) == 0 {
		if pr.started {
			fmt.Fprintln(pr.W)
		}
		if skipped {
			fmt.Fprintf(pr.W, "%s %s: the checks that ran passed, and some were skipped.\n", pr.glyph(MarkSkip), pr.P.Bold("Verification incomplete"))
		} else {
			fmt.Fprintf(pr.W, "%s %s: every check passed.\n", pr.glyph(MarkOK), pr.P.Bold("Setup ready"))
		}
		return
	}
	pr.Title("Setup needs attention")
	for _, a := range actions {
		if len(a.names) == 0 {
			pr.fix("  "+pr.glyph(a.mark)+" ", "    ", a.fix)
			continue
		}
		fmt.Fprintf(pr.W, "  %s %s\n", pr.glyph(a.mark), strings.Join(a.names, ", "))
		pr.fix("    ", "    ", a.fix)
	}
}

func (pr *Printer) fix(lead, hang, fix string) {
	if first, rest, ok := strings.Cut(fix, "\n"); ok {
		pr.fix(lead, hang, first)
		pr.fix(hang, hang, rest)
		return
	}
	if cmd, ok := bareCommand(fix); ok {
		fmt.Fprintln(pr.W, lead+pr.P.Command(cmd))
		return
	}
	lines := style.Wrap(fix, pr.width(hang))
	fmt.Fprintln(pr.W, lead+fixText(pr.P, lines[0]))
	for _, l := range lines[1:] {
		fmt.Fprintln(pr.W, hang+pr.P.Commands(l))
	}
}

func bareCommand(fix string) (string, bool) {
	if inner, ok := strings.CutPrefix(fix, "`"); ok && strings.HasSuffix(inner, "`") && !strings.Contains(inner[:len(inner)-1], "`") {
		return inner[:len(inner)-1], true
	}
	if strings.HasPrefix(fix, "terma ") && !strings.ContainsAny(fix, "(—;`") {
		return fix, true
	}
	return "", false
}

func (pr *Printer) wrapped(lead, hang, text, note string) {
	width := pr.width(hang)
	lines := style.Wrap(text, width)
	last := len(lines) - 1
	beside := note != "" && (width <= 0 || runes(lines[last])+2+runes(note) <= width)
	for i, l := range lines {
		prefix := hang
		if i == 0 {
			prefix = lead
		}
		l = pr.P.Commands(l)
		if i == last && beside {
			l += "  " + pr.P.Dim(note)
		}
		fmt.Fprintln(pr.W, prefix+l)
	}
	if note != "" && !beside {
		pr.block(hang, hang, note, pr.P.Dim)
	}
}

func (pr *Printer) block(lead, hang, text string, draw func(string) string) {
	for i, l := range style.Wrap(text, pr.width(hang)) {
		fmt.Fprintln(pr.W, pick(i == 0, lead, hang)+draw(l))
	}
}

func (pr *Printer) width(indent string) int {
	if pr.Cols <= 0 {
		return 0
	}
	return max(pr.Cols-runes(indent), 20)
}

func runes(s string) int { return utf8.RuneCountInString(s) }

func pad(s string, n int) string { return s + strings.Repeat(" ", max(n-runes(s), 0)) }

func RenderCheck(w io.Writer, c Check) { NewPrinter(w).Check(c) }

func RenderSummary(w io.Writer, r Report) {
	(&Printer{W: w, P: style.For(w), Cols: style.Columns(w), started: true}).Summary(r)
}

func fixText(p style.Palette, fix string) string {
	if !strings.HasPrefix(fix, "terma ") {
		return p.Commands(fix)
	}
	head, tail := fix, ""
	if i := strings.IndexAny(fix, "(—;"); i > 0 {
		head = strings.TrimRight(fix[:i], " ")
		tail = fix[len(head):]
	}
	return p.Command(head) + p.Commands(tail)
}

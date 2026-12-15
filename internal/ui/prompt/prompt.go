package prompt

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

type Kind int

const (
	Check Kind = iota
	Radio
)

type Item struct {
	Label    string
	Detail   string
	Kind     Kind
	Group    int
	Selected bool
	Disabled bool
	Reason   string
	Heading  string
}

type Form struct {
	Title  string
	Items  []Item
	Choice bool

	cursor int
}

var ErrCancelled = errors.New("cancelled")

var ErrNoTerminal = errors.New("no terminal to prompt on")

type key int

const (
	keyNone key = iota
	keyUp
	keyDown
	keyToggle
	keyEnter
	keyAll
	keyClear
	keyCancel
)

func Interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
}

func Run(f *Form) ([]Item, error) {
	if !Interactive() {
		return nil, ErrNoTerminal
	}
	f.init()

	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, fmt.Errorf("raw terminal: %w", err)
	}
	defer func() { _ = term.Restore(fd, state) }()

	out := os.Stderr
	p := style.For(out)
	var prev frame
	draw := func() {
		width, height, err := term.GetSize(int(out.Fd()))
		if err != nil {
			width, height = 0, 0
		}
		next := f.render(p, width, height)
		next.draw(out, prev)
		prev = next
	}
	draw()

	buf := make([]byte, 64)
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			return nil, fmt.Errorf("read key: %w", err)
		}
		var done, cancelled bool
		for _, tok := range tokens(buf[:n]) {
			if done, cancelled = f.handle(decode(tok)); done || cancelled {
				break
			}
		}
		if cancelled {
			fmt.Fprint(out, "\r\n")
			return nil, ErrCancelled
		}
		draw()
		if done {
			fmt.Fprint(out, "\r\n")
			return f.Items, nil
		}
	}
}

func Choose(title string, items []Item) (int, error) {
	f := &Form{Title: title, Items: items, Choice: true}
	chosen, err := Run(f)
	if err != nil {
		return -1, err
	}
	for i, it := range chosen {
		if it.Selected {
			return i, nil
		}
	}
	return -1, ErrCancelled
}

func tokens(b []byte) [][]byte {
	var out [][]byte
	for i := 0; i < len(b); {
		if b[i] == 0x1b && i+2 < len(b) && b[i+1] == '[' {
			out = append(out, b[i:i+3])
			i += 3
			continue
		}
		out = append(out, b[i:i+1])
		i++
	}
	return out
}

func (f *Form) init() {
	f.cursor = 0
	if f.Choice {
		for i, it := range f.Items {
			if it.Selected && !it.Disabled {
				f.cursor = i
				return
			}
		}
	}
	for i, it := range f.Items {
		if !it.Disabled {
			f.cursor = i
			return
		}
	}
}

func (f *Form) handle(k key) (done, cancelled bool) {
	switch k {
	case keyUp:
		f.move(-1)
	case keyDown:
		f.move(1)
	case keyToggle:
		if f.Choice {
			return f.handle(keyEnter)
		}
		f.toggle(f.cursor)
	case keyAll:
		if f.Choice {
			break
		}
		for i := range f.Items {
			if f.Items[i].Kind == Check && !f.Items[i].Disabled {
				f.Items[i].Selected = true
			}
		}
	case keyClear:
		if f.Choice {
			break
		}
		for i := range f.Items {
			if f.Items[i].Kind == Check && !f.Items[i].Disabled {
				f.Items[i].Selected = false
			}
		}
	case keyEnter:
		if f.Choice {
			if f.cursor < 0 || f.cursor >= len(f.Items) || f.Items[f.cursor].Disabled {
				return false, false
			}
			for i := range f.Items {
				f.Items[i].Selected = i == f.cursor
			}
		}
		return true, false
	case keyCancel:
		return false, true
	}
	return false, false
}

func (f *Form) move(delta int) {
	for i := f.cursor + delta; i >= 0 && i < len(f.Items); i += delta {
		if !f.Items[i].Disabled {
			f.cursor = i
			return
		}
	}
}

func (f *Form) toggle(i int) {
	if i < 0 || i >= len(f.Items) || f.Items[i].Disabled {
		return
	}
	it := &f.Items[i]
	if it.Kind == Check {
		it.Selected = !it.Selected
		return
	}
	for j := range f.Items {
		if f.Items[j].Kind == Radio && f.Items[j].Group == it.Group {
			f.Items[j].Selected = j == i
		}
	}
}

func decode(b []byte) key {
	switch {
	case len(b) == 0:
		return keyNone
	case len(b) >= 3 && b[0] == 0x1b && b[1] == '[':
		switch b[2] {
		case 'A':
			return keyUp
		case 'B':
			return keyDown
		}
		return keyNone
	case len(b) == 1:
		switch b[0] {
		case 0x1b, 'q', 0x03, 0x04:
			return keyCancel
		case 'k':
			return keyUp
		case 'j':
			return keyDown
		case ' ', 'x':
			return keyToggle
		case '\r', '\n':
			return keyEnter
		case 'a':
			return keyAll
		case 'n':
			return keyClear
		}
	}
	return keyNone
}

const clearLine = "\x1b[2K"

func (f *Form) render(p style.Palette, termWidth, termHeight int) frame {
	dim, bold, brand := p.Dim, p.Bold, p.Brand
	next := frame{width: termWidth, height: termHeight}
	line := func(s string) {
		rows := lineRows(s, termWidth)
		next.lines = append(next.lines, frameLine{text: s, rows: rows})
		next.rows += rows
	}

	if f.Title != "" {
		line(bold(f.Title))
		if f.Choice {
			line(dim("  ↑/↓ move   enter select   esc cancel"))
		} else {
			line(dim("  ↑/↓ move   space toggle   a all   n none   enter confirm   esc cancel"))
		}
		line("")
	}

	width, side, sections := 0, false, false
	for _, it := range f.Items {
		width = max(width, utf8.RuneCountInString(it.Label))
		side = side || it.aside() != ""
		sections = sections || it.Heading != ""
	}
	if !side {
		width = 0
	}
	lead := 2 + width + len(detailGap)
	if sections {
		lead += len(sectionIndent)
	}
	if !f.Choice {
		lead += 4
	}
	room := cmp.Or(termWidth, fallbackWidth) - 1 - lead

	indent := ""
	for i, it := range f.Items {
		if it.Heading != "" {
			indent = sectionIndent
			if i > 0 {
				line("")
			}
			line("  " + it.Heading)
		}
		here := i == f.cursor && !it.Disabled
		cursor := "  " + indent
		if here {
			cursor = brand("❯") + " " + indent
		}
		label := it.Label
		aside := truncate(it.aside(), room)
		if aside != "" {
			label += strings.Repeat(" ", width-utf8.RuneCountInString(label)) + detailGap
		}
		box := ""
		if !f.Choice {
			box = checkbox(it, brand) + " "
		}
		var text string
		switch {
		case it.Disabled:
			text = dim(cursor + box + label + aside)
		case f.Choice && here:
			text = cursor + brand(label) + dim(aside)
		default:
			text = cursor + box + label + dim(aside)
		}
		line(text)
	}
	return next
}

const sectionIndent = "  "

const detailGap = "  "

const fallbackWidth = 80

func checkbox(it Item, brand func(string) string) string {
	switch {
	case it.Kind == Radio && it.Selected:
		return brand("(•)")
	case it.Kind == Radio:
		return "( )"
	case it.Selected:
		return brand("[x]")
	}
	return "[ ]"
}

func (it Item) aside() string {
	s := it.Detail
	if it.Disabled && it.Reason != "" {
		s = it.Reason
	}
	return plain(s)
}

func plain(s string) string {
	s = csiEscape.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n < 2 {
		return ""
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:n-1]), " ") + "…"
}

var csiEscape = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

func visibleWidth(s string) int {
	return utf8.RuneCountInString(csiEscape.ReplaceAllString(s, ""))
}

func lineRows(s string, termWidth int) int {
	if termWidth <= 0 {
		return 1
	}
	if vis := visibleWidth(s); vis > termWidth {
		return (vis + termWidth - 1) / termWidth
	}
	return 1
}

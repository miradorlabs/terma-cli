package prompt

import (
	"fmt"
	"io"
	"strings"
)

type frameLine struct {
	text string
	rows int
}

type frame struct {
	width, height int
	lines         []frameLine
	rows          int
}

func (f frame) draw(w io.Writer, prev frame) {
	var buf strings.Builder
	if f.canUpdate(prev) {
		f.drawChanges(&buf, prev)
	} else {
		if prev.rows > 0 {
			fmt.Fprintf(&buf, "\x1b[%dA\r\x1b[0J", prev.rows)
		}
		for _, line := range f.lines {
			buf.WriteString(clearLine + line.text + "\r\n")
		}
	}
	if buf.Len() > 0 {
		fmt.Fprint(w, buf.String())
	}
}

func (f frame) canUpdate(prev frame) bool {
	if f.width != prev.width || f.height != prev.height || len(f.lines) != len(prev.lines) {
		return false
	}
	up := f.rows
	for i, line := range f.lines {
		old := prev.lines[i]
		if line.rows != old.rows {
			return false
		}
		if line.text != old.text {
			if f.width <= 0 || up >= f.height {
				return false
			}
			if line.rows > 1 && visibleWidth(line.text) < visibleWidth(old.text) {
				return false
			}
		}
		up -= line.rows
	}
	return true
}

func (f frame) drawChanges(buf *strings.Builder, prev frame) {
	cursor := f.rows
	row := 0
	for i, line := range f.lines {
		if line.text != prev.lines[i].text {
			if cursor > row {
				fmt.Fprintf(buf, "\x1b[%dA\r", cursor-row)
			} else if cursor < row {
				fmt.Fprintf(buf, "\x1b[%dB", row-cursor)
			}
			buf.WriteString(clearLine + line.text + "\r\n")
			cursor = row + line.rows
		}
		row += line.rows
	}
	if cursor < f.rows {
		fmt.Fprintf(buf, "\x1b[%dB", f.rows-cursor)
	}
}

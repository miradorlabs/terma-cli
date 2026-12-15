package prompt

import (
	"bytes"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

type recordingWriter struct {
	buf    bytes.Buffer
	writes int
}

func (w *recordingWriter) Write(b []byte) (int, error) {
	w.writes++
	return w.buf.Write(b)
}

func TestRedrawOnlyChangedRows(t *testing.T) {
	t.Parallel()
	f := form()
	f.init()
	prev := f.render(style.Plain(), 80, 24)
	for _, tc := range []struct {
		key  key
		want []string
	}{
		{keyUp, nil},
		{keyDown, []string{"    [x] Traces", "❯   [x] Events"}},
		{keyToggle, []string{"❯   [ ] Events"}},
		{keyUp, []string{"❯   [x] Traces", "    [ ] Events"}},
		{keyClear, []string{"❯   [ ] Traces", "    [ ] Metrics"}},
		{keyClear, nil},
	} {
		f.handle(tc.key)
		var out recordingWriter
		next := f.render(style.Plain(), 80, 24)
		next.draw(&out, prev)
		prev = next
		got := out.buf.String()
		if len(tc.want) == 0 {
			if out.writes != 0 {
				t.Errorf("unchanged prompt wrote %q", got)
			}
			continue
		}
		if out.writes != 1 || strings.Contains(got, "\x1b[0J") || strings.Count(got, "\r\n") != len(tc.want) {
			t.Errorf("want %d changed lines in one write, got %d writes: %q", len(tc.want), out.writes, got)
		}
		for _, line := range tc.want {
			if !strings.Contains(got, line+"\r\n") {
				t.Errorf("missing %q in %q", line, got)
			}
		}
	}
}

func TestRedrawSkipsWrappedRowsAndRestoresCursor(t *testing.T) {
	t.Parallel()
	f := &Form{Choice: true, Items: []Item{
		{Label: "First"},
		{Label: "Unavailable", Disabled: true},
		{Label: "Second", Heading: "More"},
		{Label: "Another option"},
	}}
	f.init()
	prev := f.render(style.Plain(), 10, 24)
	f.handle(keyDown)
	var buf bytes.Buffer
	f.render(style.Plain(), 10, 24).draw(&buf, prev)
	want := "\x1b[8A\r" + clearLine + "  First\r\n" +
		"\x1b[4B" + clearLine + "❯   Second\r\n" + "\x1b[2B"
	if got := buf.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestRedrawAfterResize(t *testing.T) {
	t.Parallel()
	f := form()
	f.init()
	prev := f.render(style.Plain(), 80, 24)
	for _, next := range []frame{f.render(style.Plain(), 40, 24), f.render(style.Plain(), 80, 30)} {
		var out recordingWriter
		next.draw(&out, prev)
		var full bytes.Buffer
		next.draw(&full, frame{})
		if got := out.buf.String(); out.writes != 1 || got != "\x1b[11A\r\x1b[0J"+full.String() {
			t.Errorf("expected one full redraw on resize, got %d writes: %q", out.writes, got)
		}
	}
}

func TestRedrawWhenTitleHasScrolledOffscreen(t *testing.T) {
	t.Parallel()
	f := form()
	for _, height := range []int{8, 7} {
		f.init()
		prev := f.render(style.Plain(), 80, height)
		f.handle(keyDown)
		var buf bytes.Buffer
		f.render(style.Plain(), 80, height).draw(&buf, prev)
		if full := strings.Contains(buf.String(), "\x1b[0J"); full != (height == 7) {
			t.Errorf("height %d: unexpected redraw %q", height, buf.String())
		}
	}
}

func TestRedrawShorterWrappedLine(t *testing.T) {
	t.Parallel()
	f := &Form{Items: []Item{{Label: "123456789012"}}}
	prev := f.render(style.Plain(), 10, 24)
	f.Items[0].Label = "123456"
	next := f.render(style.Plain(), 10, 24)
	var buf bytes.Buffer
	next.draw(&buf, prev)
	if prev.rows != 2 || next.rows != 2 || !strings.Contains(buf.String(), "\x1b[0J") {
		t.Errorf("shortened second row must be cleared: %q", buf.String())
	}
}

func TestRedrawUnknownTerminalSize(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{0, 0}, {0, 24}, {80, 0}} {
		f := form()
		f.init()
		prev := f.render(style.Plain(), size[0], size[1])
		var buf bytes.Buffer
		prev.draw(&buf, prev)
		if buf.Len() != 0 {
			t.Errorf("unchanged prompt wrote %q", buf.String())
		}
		f.handle(keyDown)
		f.render(style.Plain(), size[0], size[1]).draw(&buf, prev)
		if !strings.Contains(buf.String(), "\x1b[0J") {
			t.Errorf("size %v: expected full redraw, got %q", size, buf.String())
		}
	}
}

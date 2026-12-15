package prompt

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

func form() *Form {
	return &Form{
		Title: "What should Claude Code send?",
		Items: []Item{
			{Label: "Traces", Selected: true, Heading: "Data"},
			{Label: "Events", Selected: true},
			{Label: "Metrics", Selected: true},
			{Label: "Global", Kind: Radio, Group: 1, Selected: true, Heading: "Where"},
			{Label: "Local", Kind: Radio, Group: 1},
		},
	}
}

func selected(f *Form) []bool {
	out := make([]bool, len(f.Items))
	for i, it := range f.Items {
		out[i] = it.Selected
	}
	return out
}

func drive(f *Form, keys ...key) (done, cancelled bool) {
	f.init()
	for _, k := range keys {
		if done, cancelled = f.handle(k); done || cancelled {
			return
		}
	}
	return
}

func TestSpaceTogglesACheckbox(t *testing.T) {
	t.Parallel()
	f := form()
	drive(f, keyToggle, keyDown, keyToggle, keyToggle)
	if got := selected(f); got[0] || !got[1] {
		t.Fatalf("selected = %v, want traces off and events back on", got)
	}
}

func TestRadioIsExclusiveAndNeverEmpty(t *testing.T) {
	t.Parallel()
	f := form()
	drive(f, keyDown, keyDown, keyDown, keyDown, keyToggle)
	if got := selected(f); got[3] || !got[4] {
		t.Fatalf("selected = %v, want local chosen and global cleared", got)
	}
	f.handle(keyToggle)
	if got := selected(f); got[3] || !got[4] {
		t.Fatalf("selected = %v after re-toggle, want unchanged", got)
	}
}

func TestAllAndNoneTouchOnlyCheckboxes(t *testing.T) {
	t.Parallel()
	f := form()
	drive(f, keyClear)
	if got := selected(f); got[0] || got[1] || got[2] || !got[3] {
		t.Fatalf("after n: %v, want every checkbox off and the radio untouched", got)
	}
	f.handle(keyAll)
	if got := selected(f); !got[0] || !got[1] || !got[2] || !got[3] || got[4] {
		t.Fatalf("after a: %v, want every checkbox on and the radio untouched", got)
	}
}

func TestCursorSkipsDisabledItemsAndStopsAtTheEnds(t *testing.T) {
	t.Parallel()
	f := form()
	f.Items[4].Disabled = true
	f.init()
	for range 10 {
		f.handle(keyDown)
	}
	if f.cursor != 3 {
		t.Fatalf("cursor = %d, want 3 — the disabled last item is not a landing spot", f.cursor)
	}
	for range 10 {
		f.handle(keyUp)
	}
	if f.cursor != 0 {
		t.Fatalf("cursor = %d, want 0", f.cursor)
	}
	f.toggle(4)
	if f.Items[4].Selected {
		t.Fatal("a disabled item must not toggle")
	}
}

func TestInitLandsOnTheFirstEnabledItem(t *testing.T) {
	t.Parallel()
	f := form()
	f.Items[0].Disabled = true
	f.init()
	if f.cursor != 1 {
		t.Fatalf("cursor = %d, want 1", f.cursor)
	}
}

func TestEnterFinishesAndEscapeCancels(t *testing.T) {
	t.Parallel()
	f := form()
	if done, cancelled := drive(f, keyEnter); !done || cancelled {
		t.Fatalf("enter: done=%v cancelled=%v", done, cancelled)
	}
	f = form()
	if done, cancelled := drive(f, keyCancel); done || !cancelled {
		t.Fatalf("cancel: done=%v cancelled=%v", done, cancelled)
	}
}

func TestDecodeKeys(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in   string
		want key
	}{
		{"\x1b[A", keyUp}, {"\x1b[B", keyDown}, {"k", keyUp}, {"j", keyDown},
		{" ", keyToggle}, {"x", keyToggle}, {"\r", keyEnter}, {"\n", keyEnter},
		{"a", keyAll}, {"n", keyClear},
		{"\x1b", keyCancel}, {"q", keyCancel}, {"\x03", keyCancel}, {"\x04", keyCancel},
		{"z", keyNone}, {"\x1b[C", keyNone}, {"", keyNone},
	} {
		if got := decode([]byte(tc.in)); got != tc.want {
			t.Errorf("decode(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestRenderCountsEveryLineItWrites(t *testing.T) {
	t.Parallel()
	f := form()
	f.Items[4].Disabled, f.Items[4].Reason = true, "Codex has no repository settings"
	f.init()
	var buf bytes.Buffer
	rendered := f.render(style.Plain(), 0, 0)
	rendered.draw(&buf, frame{})
	lines := rendered.rows
	got := strings.Count(buf.String(), "\r\n")
	if got != lines {
		t.Fatalf("render reported %d lines, wrote %d", lines, got)
	}
	out := buf.String()
	for _, want := range []string{
		"What should Claude Code send?",
		"❯   [x] Traces",
		"    [x] Events",
		"    (•) Global",
		"    ( ) Local    Codex has no repository settings",
		"  Data", "  Where",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("frame lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b[2m") {
		t.Error("colour disabled, yet the frame carries SGR sequences")
	}
	if !strings.Contains(out, clearLine) {
		t.Error("every line must be cleared before it is redrawn")
	}
}

func TestRenderCountsWrappedPhysicalRows(t *testing.T) {
	t.Parallel()
	f := &Form{
		Title: strings.Repeat("x", 45),
		Items: []Item{{Label: strings.Repeat("y", 45), Kind: Check}},
	}
	f.init()

	var buf bytes.Buffer
	rendered := f.render(style.Plain(), 20, 0)
	rendered.draw(&buf, frame{})
	lines := rendered.rows
	if logical := strings.Count(buf.String(), "\r\n"); lines <= logical {
		t.Fatalf("wrapped render must count physical rows: reported %d, logical lines %d", lines, logical)
	}

	buf.Reset()
	rendered = f.render(style.Plain(), 0, 0)
	rendered.draw(&buf, frame{})
	if got, logical := rendered.rows, strings.Count(buf.String(), "\r\n"); got != logical {
		t.Fatalf("unknown width must count one row per line: reported %d, logical %d", got, logical)
	}
}

func TestTokensSplitsBatchedInput(t *testing.T) {
	t.Parallel()
	got := tokens([]byte("\x1b[B \x1b[A\r"))
	want := []string{"\x1b[B", " ", "\x1b[A", "\r"}
	if len(got) != len(want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	for i := range want {
		if string(got[i]) != want[i] {
			t.Errorf("token %d = %q, want %q", i, got[i], want[i])
		}
	}
	if got := tokens([]byte("x\x1b")); len(got) != 2 || decode(got[1]) != keyCancel {
		t.Fatalf("trailing escape: %q", got)
	}
}

func choice() *Form {
	return &Form{
		Title:  "Select a project:",
		Choice: true,
		Items: []Item{
			{Label: "Acme Web"},
			{Label: "Acme API", Detail: "(current)", Selected: true},
			{Label: "Acme Docs"},
		},
	}
}

func TestChoiceEnterKeepsTheCurrentItem(t *testing.T) {
	t.Parallel()
	f := choice()
	if done, _ := drive(f, keyEnter); !done {
		t.Fatal("enter should finish a choice")
	}
	if got := selected(f); got[0] || !got[1] || got[2] {
		t.Fatalf("selected = %v, want the current item kept", got)
	}
}

func TestChoiceArrowsThenEnterPicksOne(t *testing.T) {
	t.Parallel()
	f := choice()
	drive(f, keyDown, keyEnter)
	if got := selected(f); got[0] || got[1] || !got[2] {
		t.Fatalf("selected = %v, want the last item alone", got)
	}
	f = choice()
	drive(f, keyUp, keyUp, keyUp, keyToggle)
	if got := selected(f); !got[0] || got[1] || got[2] {
		t.Fatalf("selected = %v, want the first item alone", got)
	}
}

func TestChoiceIgnoresCheckboxKeys(t *testing.T) {
	t.Parallel()
	f := choice()
	if done, cancelled := drive(f, keyAll, keyClear); done || cancelled {
		t.Fatalf("a/n finished the choice: done=%v cancelled=%v", done, cancelled)
	}
	if got := selected(f); got[0] || !got[1] || got[2] {
		t.Fatalf("selected = %v, want untouched", got)
	}
	if _, cancelled := drive(choice(), keyCancel); !cancelled {
		t.Fatal("esc should cancel")
	}
}

func TestChoiceRendersAList(t *testing.T) {
	t.Parallel()
	f := choice()
	f.init()
	var buf bytes.Buffer
	f.render(style.Plain(), 0, 0).draw(&buf, frame{})
	out := buf.String()
	if strings.Contains(out, "( )") || strings.Contains(out, "[ ]") || !strings.Contains(out, "enter select") {
		t.Fatalf("a choice is a list, not a form of boxes:\n%s", out)
	}
	if !strings.Contains(out, "❯ Acme API   (current)") {
		t.Fatalf("the cursor should rest on the current item:\n%s", out)
	}
}

func renderPlain(f *Form, width int) []string {
	f.init()
	var buf bytes.Buffer
	f.render(style.Plain(), width, 0).draw(&buf, frame{})
	return strings.Split(strings.TrimSuffix(strings.ReplaceAll(buf.String(), clearLine, ""), "\r\n"), "\r\n")
}

func projectPicker() *Form {
	return &Form{
		Title: "Where do you want to send your session data?",
		Items: []Item{
			{Label: "Personal", Selected: true},
			{Label: "Sim", Heading: "Terma Demo", Detail: "Live synthetic AI-coding telemetry: autonomous agents writing code, tokens and cost, and git commits, PRs and merges from the Terma demo simulator"},
			{Label: "Platform engineering", Detail: "Core services", Selected: true},
		},
	}
}

func TestRenderTruncatesDetailsToTheTerminalWidth(t *testing.T) {
	t.Parallel()
	for _, width := range []int{100, 60} {
		var sim string
		for _, l := range renderPlain(projectPicker(), width)[2:] {
			if strings.Contains(l, "Sim") {
				sim = l
			}
			if utf8.RuneCountInString(l) >= width {
				t.Errorf("width %d: line of %d columns would wrap: %q", width, utf8.RuneCountInString(l), l)
			}
		}
		if !strings.HasSuffix(sim, "…") || !strings.Contains(sim, "Live") {
			t.Errorf("width %d: long description not cut with an ellipsis: %q", width, sim)
		}
	}
	for _, l := range renderPlain(projectPicker(), 0)[2:] {
		if utf8.RuneCountInString(l) >= fallbackWidth {
			t.Errorf("unknown width: line of %d columns: %q", utf8.RuneCountInString(l), l)
		}
	}
}

func TestRenderAlignsDetailsToTheLongestLabel(t *testing.T) {
	t.Parallel()
	lines := renderPlain(projectPicker(), 200)
	want := []string{
		"❯ [x] Personal",
		"  Terma Demo",
		"    [ ] Sim                   Live synthetic",
		"    [x] Platform engineering  Core services",
	}
	for _, w := range want {
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, w) }) {
			t.Errorf("frame lacks a line starting %q:\n%s", w, strings.Join(lines, "\n"))
		}
	}
	if !slices.Contains(lines, "❯ [x] Personal") {
		t.Errorf("a label with nothing beside it carries no padding:\n%s", strings.Join(lines, "\n"))
	}
}

func TestRenderReservesNoDetailColumnWithoutDetails(t *testing.T) {
	t.Parallel()
	lines := renderPlain(&Form{Items: []Item{{Label: "A"}, {Label: "A much longer label"}}}, 0)
	if lines[0] != "❯ [ ] A" || lines[1] != "  [ ] A much longer label" {
		t.Fatalf("labels padded with no details:\n%s", strings.Join(lines, "\n"))
	}
}

func TestRenderDrawsDetailsAsPlainText(t *testing.T) {
	t.Parallel()
	lines := renderPlain(&Form{Items: []Item{{Label: "Sim", Detail: "Live \x1b[4mautonomous\x1b[24m\nagents\tand `cost`"}}}, 0)
	if len(lines) != 1 || lines[0] != "❯ [ ] Sim  Live autonomous agents and `cost`" {
		t.Fatalf("detail not drawn as one line of plain text: %q", lines)
	}
}

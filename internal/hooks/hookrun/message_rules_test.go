package hookrun

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/trailer"
)

func TestWhenACommitIsStamped(t *testing.T) {
	const (
		now   = "before the editor"
		after = "after the editor"
		never = "never"
		hints = "\n# Please enter the commit message\n#\n# On branch main\n"
		cut   = "\n# ------------------------ >8 ------------------------\n# Do not modify\ndiff --git a/a b/a\n"
	)
	plain := messageRules{commentChar: "#"}
	quiet := messageRules{commentChar: "#", noEditor: true}
	with := func(cleanup string) messageRules { return messageRules{commentChar: "#", cleanup: cleanup} }
	for _, tc := range []struct {
		name           string
		rules          messageRules
		source, before string
		edited, char   string
		want           string
		stamped        string
	}{
		{name: "closed without a message", rules: plain, before: hints, edited: hints, want: never},
		{name: "emptied", rules: plain, before: hints, edited: "", want: never},
		{name: "only signed off", rules: plain, before: "\nSigned-off-by: a\n" + hints, edited: "\nSigned-off-by: a\n" + hints, want: never},
		{name: "only git's hints edited", rules: plain, before: hints, edited: "\n# Please enter\n", want: never},
		{name: "written", rules: plain, before: hints, edited: "subject\n" + hints, want: after, stamped: "subject\n\nAgent-Session-Id: s\n" + hints},
		{name: "written above the diff", rules: plain, before: cut, edited: "subject\n" + cut, want: after, stamped: "subject\n\nAgent-Session-Id: s\n" + cut},
		{name: "a subject filled in and kept", rules: plain, before: "ABC-1\n" + hints, edited: "ABC-1\n" + hints, want: after},
		{name: "a template left as it is", rules: plain, source: "template", before: "Ticket:\n" + hints, edited: "Ticket:\n" + hints, want: never},
		{name: "a template with only its hints removed", rules: with("whitespace"), source: "template", before: "Ticket:\n" + hints, edited: "Ticket:\n", want: never},
		{name: "a template filled in", rules: plain, source: "template", before: "Ticket:\n" + hints, edited: "Ticket: 1\n" + hints, want: after},
		{name: "an issue number above a template, scissors cleanup", rules: with("scissors"), source: "template", before: "Ticket:\n" + cut, edited: "#123 fix\nTicket:\n" + cut, want: after},
		{name: "a template left as it is, scissors cleanup", rules: with("scissors"), source: "template", before: "Ticket:\n" + cut, edited: "Ticket:\n" + cut, want: never},
		{name: "a template with a line removed, whitespace cleanup", rules: with("whitespace"), source: "template", before: "Ticket:\nWhy:\n" + hints, edited: "Ticket:\n" + hints, want: after},
		{name: "a template without its hints under git -c core.commentChar", rules: plain, source: "template", before: "Ticket:\n\n; hint\n", edited: "Ticket:\n", char: ";", want: never},
		{name: "-m", rules: quiet, source: "message", before: "subject\n", want: now},
		{name: "-m opening with an issue number", rules: quiet, source: "message", before: "#123 fix\n", want: now, stamped: "#123 fix\n\nAgent-Session-Id: s\n"},
		{name: "-m of comments, strip cleanup", rules: messageRules{commentChar: "#", cleanup: "strip", noEditor: true}, source: "message", before: "# nothing\n", edited: "# nothing\n", want: never},
		{name: "an empty -m", rules: quiet, source: "message", before: "", edited: "", want: never},
		{name: "a message git's hints follow", rules: quiet, source: "commit", before: "by hand\n" + hints, want: now, stamped: "by hand\n\nAgent-Session-Id: s\n" + hints},
		{name: "an issue number, whitespace cleanup", rules: with("whitespace"), before: hints, edited: "#123 fix\n", want: after, stamped: "#123 fix\n\nAgent-Session-Id: s\n"},
		{name: "an issue number above the diff, verbatim cleanup", rules: with("verbatim"), before: cut, edited: "#123 fix\n" + cut, want: after, stamped: "#123 fix\n\nAgent-Session-Id: s\n" + cut},
		{name: "an issue number, scissors cleanup", rules: with("scissors"), before: cut, edited: "#123 fix\n" + cut, want: after, stamped: "#123 fix\n\nAgent-Session-Id: s\n" + cut},
		{name: "closed, scissors cleanup", rules: with("scissors"), before: cut, edited: cut, want: never},
		{name: "closed under git -c core.commentChar", rules: plain, before: "\n; hint\n", edited: "\n; hint\n", char: ";", want: never},
		{name: "a heading under another comment character", rules: messageRules{commentChar: ";"}, before: "\n; hint\n", edited: "# heading\n; hint\n", want: after, stamped: "# heading\n\nAgent-Session-Id: s\n; hint\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, message := now, tc.before
			comments, wait := tc.rules.beforeEditor(tc.source, tc.before)
			if wait {
				if tc.char != "" {
					tc.rules.commentChar = tc.char
				}
				var stamp bool
				got, message = never, tc.edited
				d := draft{Source: tc.source, Template: tc.before}
				if comments, stamp = tc.rules.afterEditor(d, tc.edited); stamp {
					got = after
				}
			}
			if got != tc.want {
				t.Fatalf("stamped %s, want %s", got, tc.want)
			}
			if tc.stamped == "" {
				return
			}
			if text, _ := trailer.Stamp(message, []trailer.Trailer{{SessionID: "s"}}, comments); text != tc.stamped {
				t.Errorf("stamped as %q, want %q", text, tc.stamped)
			}
		})
	}
}

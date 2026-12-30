package trailer

import (
	"strings"
	"testing"
)

const template = `

# Please enter the commit message for your changes. Lines starting
# with '#' will be ignored, and an empty message aborts the commit.
#
# On branch main
# Changes to be committed:
#	modified:   src/a.go
#
`

func TestStampOntoPlainMessage(t *testing.T) {
	t.Parallel()
	msg := "Fix the flaky test\n\nIt raced the ticker.\n" + template
	out, changed := Stamp(msg, []Trailer{{SessionID: "s1", Tool: "claude-code/2.1"}}, "#")
	if !changed {
		t.Fatal("expected a change")
	}
	want := "Fix the flaky test\n\nIt raced the ticker.\n\nAgent-Session-Id: s1\nAgent-Tool: claude-code/2.1\n"
	if !strings.HasPrefix(out, want) {
		t.Fatalf("unexpected message:\n%s", out)
	}
	if !strings.Contains(out, "# On branch main") {
		t.Fatal("comment block was dropped")
	}
	if idx := strings.Index(out, "Agent-Session-Id"); idx > strings.Index(out, "# Please enter") {
		t.Fatal("trailers landed below the comments")
	}
}

func TestStampJoinsExistingTrailerBlock(t *testing.T) {
	t.Parallel()
	msg := "Add thing\n\nCo-authored-by: A <a@x.io>\nSigned-off-by: B <b@x.io>\n"
	out, _ := Stamp(msg, []Trailer{{SessionID: "s1"}}, "#")
	want := "Add thing\n\nCo-authored-by: A <a@x.io>\nSigned-off-by: B <b@x.io>\nAgent-Session-Id: s1\n"
	if out != want {
		t.Fatalf("got:\n%q\nwant:\n%q", out, want)
	}
}

func TestStampIsIdempotent(t *testing.T) {
	t.Parallel()
	msg := "Add thing\n\nAgent-Session-Id: s1\nAgent-Tool: codex/1.0\n"
	out, changed := Stamp(msg, []Trailer{{SessionID: "s1", Tool: "codex/1.0"}}, "#")
	if changed || out != msg {
		t.Fatalf("expected no change, got changed=%v:\n%s", changed, out)
	}
	out, changed = Stamp(msg, []Trailer{{SessionID: "s1", Tool: "codex/1.0"}, {SessionID: "s2"}}, "#")
	if !changed || !strings.HasSuffix(out, "Agent-Session-Id: s2\n") {
		t.Fatalf("second session not appended:\n%s", out)
	}
	if strings.Count(out, "Agent-Session-Id: s1") != 1 {
		t.Fatal("first session duplicated")
	}
}

func TestStampEmptyTemplateKeepsCommentsBelow(t *testing.T) {
	t.Parallel()
	out, changed := Stamp(template, []Trailer{{SessionID: "s1"}}, "#")
	if !changed {
		t.Fatal("expected a change")
	}
	if !strings.HasPrefix(out, "Agent-Session-Id: s1\n") {
		t.Fatalf("trailer should open the message:\n%s", out)
	}
	if !strings.Contains(out, "# Please enter the commit message") {
		t.Fatal("template comments lost")
	}
}

func TestStampRespectsScissors(t *testing.T) {
	t.Parallel()
	msg := "Subject\n\n# ------------------------ >8 ------------------------\n# Do not modify or remove the line above.\ndiff --git a/x b/x\n"
	out, _ := Stamp(msg, []Trailer{{SessionID: "s1"}}, "#")
	sIdx := strings.Index(out, "Agent-Session-Id")
	cIdx := strings.Index(out, ">8")
	if sIdx == -1 || cIdx == -1 || sIdx > cIdx {
		t.Fatalf("trailer must precede the scissors line:\n%s", out)
	}
}

func TestStampOneLineConventionalSubjectIsNotATrailerBlock(t *testing.T) {
	t.Parallel()
	out, _ := Stamp("fix: handle nil\n", []Trailer{{SessionID: "s1"}}, "#")
	if out != "fix: handle nil\n\nAgent-Session-Id: s1\n" {
		t.Fatalf("subject treated as trailer block:\n%q", out)
	}
}

func TestStampCustomCommentChar(t *testing.T) {
	t.Parallel()
	msg := "Subject\n\n; comment line\n"
	out, _ := Stamp(msg, []Trailer{{SessionID: "s1"}}, ";")
	if !strings.HasPrefix(out, "Subject\n\nAgent-Session-Id: s1\n") || !strings.Contains(out, "; comment line") {
		t.Fatalf("unexpected:\n%s", out)
	}
}

func TestParsePairsToolWithSession(t *testing.T) {
	t.Parallel()
	msg := "Subject\n\nAgent-Session-Id: s1\nAgent-Tool: claude-code/2\nAgent-Session-Id: s2\n# Agent-Session-Id: ignored\n"
	got := Parse(msg, "#")
	if len(got) != 2 || got[0] != (Trailer{SessionID: "s1", Tool: "claude-code/2"}) || got[1] != (Trailer{SessionID: "s2"}) {
		t.Fatalf("unexpected parse: %+v", got)
	}
}

func TestStampKeysSessionsByAgentAndID(t *testing.T) {
	t.Parallel()
	const id = "01a11fd5-7d48-7843-b64c-2cf93f9b39b5"
	msg := "Subject\n\nAgent-Session-Id: " + id + "\nAgent-Tool: codex/0.160.1\n"
	if out, changed := Stamp(msg, []Trailer{{SessionID: id, Tool: "codex/0.161.0"}}, "#"); changed {
		t.Fatalf("a version change restamped the session:\n%s", out)
	}
	out, changed := Stamp(msg, []Trailer{{SessionID: id, Tool: "claude-code/2.1.3"}}, "#")
	if !changed {
		t.Fatal("another agent's session with the same id was not stamped")
	}
	want := []Trailer{{SessionID: id, Tool: "codex/0.160.1"}, {SessionID: id, Tool: "claude-code/2.1.3"}}
	if got := Parse(out, "#"); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("parse = %+v, want %+v", got, want)
	}
}

func TestAgentSplitsVersion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tool, agent, version string }{
		{"codex/0.160.1", "codex", "0.160.1"},
		{"claude-code", "claude-code", ""},
		{"", "", ""},
	} {
		if agent, version := (Trailer{Tool: tc.tool}).Agent(); agent != tc.agent || version != tc.version {
			t.Errorf("Agent(%q) = %q, %q", tc.tool, agent, version)
		}
	}
}

func TestStampIsIdempotentForUntidyInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   Trailer
		want Trailer
	}{
		{"multiline tool after the version", Trailer{SessionID: "s1", Tool: "agent/1\nfoo"}, Trailer{SessionID: "s1", Tool: "agent/1foo"}},
		{"multiline tool before the version", Trailer{SessionID: "s1", Tool: "agent\nfoo/1"}, Trailer{SessionID: "s1", Tool: "agentfoo/1"}},
		{"untrimmed session id", Trailer{SessionID: " sess-1 ", Tool: "codex/1"}, Trailer{SessionID: "sess-1", Tool: "codex/1"}},
		{"tab padded session id", Trailer{SessionID: "\tsess-1\t", Tool: "codex/1"}, Trailer{SessionID: "sess-1", Tool: "codex/1"}},
		{"untrimmed tool", Trailer{SessionID: "s1", Tool: " tool/1 "}, Trailer{SessionID: "s1", Tool: "tool/1"}},
		{"whitespace-only tool", Trailer{SessionID: "s1", Tool: " \t "}, Trailer{SessionID: "s1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out1, changed1 := Stamp("Subject\n", []Trailer{tc.in}, "#")
			if !changed1 {
				t.Fatalf("not stamped: %q", out1)
			}
			if got := Parse(out1, "#"); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("parse = %+v, want %+v in %q", got, tc.want, out1)
			}
			if out2, changed2 := Stamp(out1, []Trailer{tc.in}, "#"); changed2 || out2 != out1 {
				t.Fatalf("second stamp changed the message:\nout1=%q\nout2=%q", out1, out2)
			}
		})
	}
}

func TestStampSkipsWhitespaceOnlySessionID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{" ", "   ", "\t", " \t "} {
		out, changed := Stamp("Subject\n", []Trailer{{SessionID: id, Tool: "codex/1"}}, "#")
		if changed || out != "Subject\n" {
			t.Fatalf("whitespace-only id %q was stamped: %q", id, out)
		}
	}
}

func TestContentIsWhatGitWouldCommit(t *testing.T) {
	for name, tc := range map[string]struct{ message, commentChar, want string }{
		"nothing":            {"", "", ""},
		"git's own hints":    {"\n# Please enter the commit message\n#\n", "", ""},
		"another prefix":     {"\n// Please enter the commit message\n", "//", ""},
		"a sign-off alone":   {"\n\nSigned-off-by: Dev <dev@example.com>\n\n# hints\n", "", ""},
		"a diff alone":       {"\n# ------------------------ >8 ------------------------\ndiff --git a/a b/a\n+x\n", "", ""},
		"comments around it": {"# say why\n\nsubject  \n\n# more\nbody\n", "", "subject\nbody"},
		"another co-author":  {"\nCo-authored-by: Pat <pat@example.com>\n", "", "Co-authored-by: Pat <pat@example.com>"},
	} {
		if got := Content(tc.message, tc.commentChar); got != tc.want {
			t.Errorf("%s: Content = %q, want %q", name, got, tc.want)
		}
	}
}

package trailer

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func propSession(rng *rand.Rand) Trailer {
	pads := []string{"", "", " ", "\t", "  \t"}
	pad := func() string { return pads[rng.IntN(len(pads))] }
	id := pad() + fmt.Sprintf("sess-%08x", rng.Uint32()) + pad()
	if rng.IntN(8) == 0 {
		id = pad() + pad()
	}
	agents := []string{"", "agent-a", "agent-b/1.2.3", "tool-x/0.9.0-rc1", "agent\nfoo/1", "agent-c/1\r\nfoo", " \t ", "\n"}
	return Trailer{
		SessionID: id,
		Tool:      pad() + agents[rng.IntN(len(agents))] + pad(),
	}
}

func propStamped(s Trailer) Trailer {
	return Trailer{
		SessionID: strings.TrimSpace(s.SessionID),
		Tool:      strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(s.Tool)),
	}
}

func propBuildMessage(rng *rand.Rand, commentChar string) (msg string, bodyLines []string, tail string, hasScissors bool) {
	bodyKinds := rng.IntN(5)
	switch bodyKinds {
	case 0:
	case 1:
		bodyLines = []string{"fix: handle edge case"}
	case 2:
		bodyLines = []string{"Subject line", "", "Paragraph one.", "Line two."}
	case 3:
		bodyLines = []string{"Add feature", "", "Co-authored-by: Alice <a@example.com>", "Signed-off-by: Bob <b@example.com>"}
	default:
		bodyLines = []string{
			"Refactor subsystem",
			"",
			"Agent-Session-Id: pre-existing-1",
			"Agent-Tool: pre-tool/1.0",
		}
	}
	var tailParts []string
	if rng.IntN(2) == 0 {
		tailParts = append(tailParts, "", commentChar+" Please enter commit message", commentChar+" On branch main")
	}
	if rng.IntN(2) == 0 {
		hasScissors = true
		tailParts = append(tailParts,
			commentChar+scissors,
			commentChar+" Do not modify above.",
			"diff --git a/a.go b/a.go",
			"Agent-Session-Id: diff-must-not-parse",
		)
	}
	if len(tailParts) > 0 {
		tail = strings.Join(tailParts, "\n") + "\n"
	}
	body := strings.Join(bodyLines, "\n")
	switch {
	case body == "":
		msg = tail
	case tail == "":
		msg = body + "\n"
	default:
		msg = body + "\n" + tail
	}
	return msg, bodyLines, tail, hasScissors
}

func TestTrailerStampIdempotenceRoundTripAndPreservationProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x54524149, 0x7766554433221100))
	commentChars := []string{"#", ";", "%", "!", ""}

	for iter := range 300 {
		cc := commentChars[rng.IntN(len(commentChars))]
		effCC := cc
		if effCC == "" {
			effCC = "#"
		}
		msg, _, _, hasScissors := propBuildMessage(rng, effCC)
		origBody, origTail := splitComments(msg, cc)
		origParsed := Parse(msg, cc)

		count := 1 + rng.IntN(4)
		sessions := make([]Trailer, 0, count)
		for range count {
			sessions = append(sessions, propSession(rng))
		}
		if rng.IntN(3) == 0 && len(sessions) > 0 {
			dup := sessions[0]
			if a, _ := dup.Agent(); a != "" {
				dup.Tool = a + "/9.9.9"
			}
			sessions = append(sessions, dup)
		}

		out1, changed1 := Stamp(msg, sessions, cc)
		out2, changed2 := Stamp(out1, sessions, cc)
		if changed2 || out2 != out1 {
			t.Fatalf("iter %d: Stamp not idempotent: changed2=%v\nout1=%q\nout2=%q", iter, changed2, out1, out2)
		}

		got := Parse(out1, cc)
		wantKeys := map[[2]string]bool{}
		for _, p := range origParsed {
			wantKeys[p.key()] = true
		}
		for _, s := range sessions {
			if w := propStamped(s); w.SessionID != "" {
				wantKeys[w.key()] = true
			}
		}
		gotKeys := map[[2]string]bool{}
		for _, p := range got {
			gotKeys[p.key()] = true
		}
		if len(gotKeys) != len(wantKeys) {
			t.Fatalf("iter %d: parsed keys %v, want %v in %q", iter, gotKeys, wantKeys, out1)
		}
		for k := range wantKeys {
			if !gotKeys[k] {
				t.Fatalf("iter %d: Parse lost session key %v from %q (got %+v)", iter, k, out1, got)
			}
		}

		if changed1 {
			trimmedBody := strings.TrimRight(origBody, " \t\r\n")
			if trimmedBody != "" && !strings.HasPrefix(out1, trimmedBody) {
				t.Fatalf("iter %d: body prefix was not preserved:\nwant prefix=%q\ngot=%q", iter, trimmedBody, out1)
			}
			if origTail != "" && !strings.HasSuffix(out1, origTail) {
				t.Fatalf("iter %d: comment/scissors tail was not preserved:\nwant suffix=%q\ngot=%q", iter, origTail, out1)
			}
			if hasScissors {
				scIdx := strings.Index(out1, effCC+scissors)
				for _, s := range sessions {
					id := propStamped(s).SessionID
					if id == "" {
						continue
					}
					sIdx := strings.Index(out1, KeySessionID+": "+id)
					if sIdx < 0 || scIdx < 0 || sIdx > scIdx {
						t.Fatalf("iter %d: session %q did not land before scissors in %q", iter, id, out1)
					}
				}
			}
		}
	}
}

func TestTrailerNewlineInjectionResistanceProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x494e4a45, 0x13579bdf2468ace0))
	separators := []string{"\n", "\r", "\r\n"}
	for iter := range 200 {
		sep := separators[rng.IntN(len(separators))]
		forged := fmt.Sprintf("Signed-off-by: Evil-%d <e@x.test>", iter)
		evilID := fmt.Sprintf("s-%d%s%s", iter, sep, forged)
		msg := "Subject line\n\n# comment\n"
		out, changed := Stamp(msg, []Trailer{{SessionID: evilID, Tool: "tool/1"}}, "#")
		if changed || out != msg {
			t.Fatalf("iter %d: multiline SessionID %q was stamped: %q", iter, evilID, out)
		}
		if strings.Contains(out, forged) {
			t.Fatalf("iter %d: forged trailer leaked into output: %q", iter, out)
		}

		evilTool := fmt.Sprintf("tool%s%s", sep, forged)
		lines := Format(Trailer{SessionID: fmt.Sprintf("ok-%d", iter), Tool: evilTool})
		for _, line := range lines {
			if strings.ContainsAny(line, "\r\n") {
				t.Fatalf("iter %d: Format emitted line break in %q", iter, line)
			}
		}
		outTool, _ := Stamp(msg, []Trailer{{SessionID: fmt.Sprintf("ok-%d", iter), Tool: evilTool}}, "#")
		body, _ := splitComments(outTool, "#")
		for line := range strings.SplitSeq(body, "\n") {
			if strings.HasPrefix(line, "Signed-off-by:") {
				t.Fatalf("iter %d: tool newline forged trailer line in %q", iter, outTool)
			}
		}
	}
}

func FuzzTrailerStampParse(f *testing.F) {
	f.Add("Subject\n\nBody\n# comment\n", "sess-1", "tool/1.0", "#")
	f.Add("fix: quick\n", "sess-2", "", "#")
	f.Add("Title\n\n# ------------------------ >8 ------------------------\ndiff\n", "sess-3", "agent/2", "#")
	f.Add("", "sess-4", "agent/3", ";")
	f.Add("Subject\n\nCo-authored-by: A <a@b.c>\n", "bad\nCo-authored-by: X", "t\nEvil: y", "#")
	f.Add("Subject\n", " sess-5 ", " tool/1 ", "#")
	f.Add("Subject\n", "   ", "agent/1", "#")
	f.Add("Subject\n", "sess-6", "agent\nfoo/1", "#")
	f.Add("Subject\n", "\tsess-7\t", " \t ", "#")

	f.Fuzz(func(t *testing.T, msg, sessionID, tool, commentChar string) {
		validCC := slices.Contains([]string{"", "#", ";", "%", "!", "|"}, commentChar)
		if !validCC {
			commentChar = "#"
		}
		if strings.ContainsAny(sessionID, "\r\n") {
			out, changed := Stamp(msg, []Trailer{{SessionID: sessionID, Tool: tool}}, commentChar)
			if changed || out != msg {
				t.Fatalf("multiline SessionID %q was stamped", sessionID)
			}
			return
		}
		s := Trailer{SessionID: sessionID, Tool: tool}
		sessions := []Trailer{s}
		want := propStamped(s)
		if want.SessionID == "" {
			out, changed := Stamp(msg, sessions, commentChar)
			if changed || out != msg {
				t.Fatalf("blank SessionID %q was stamped: %q", sessionID, out)
			}
			return
		}
		origBody, origTail := splitComments(msg, commentChar)
		out1, changed1 := Stamp(msg, sessions, commentChar)
		out2, changed2 := Stamp(out1, sessions, commentChar)
		if changed2 || out2 != out1 {
			t.Fatalf("Stamp not idempotent for msg=%q s=%+v cc=%q:\nout1=%q\nout2=%q", msg, s, commentChar, out1, out2)
		}
		parsed := Parse(out1, commentChar)
		found := false
		for _, p := range parsed {
			if p.key() == want.key() {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("Parse did not recover stamped session %+v from %q (parsed=%+v)", want, out1, parsed)
		}
		if changed1 {
			trimmedBody := strings.TrimRight(origBody, " \t\r\n")
			if trimmedBody != "" && !strings.HasPrefix(out1, trimmedBody) {
				t.Fatalf("body not preserved: prefix=%q out=%q", trimmedBody, out1)
			}
			if origTail != "" && !strings.HasSuffix(out1, origTail) {
				t.Fatalf("tail not preserved: tail=%q out=%q", origTail, out1)
			}
		}
	})
}

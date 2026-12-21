package coach

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestNudgesCaptureDeliveredGuide(t *testing.T) {
	s := open(t, t.TempDir())
	core := s.Start(prof)
	want := Nudge{Kind: kindCore, Text: core, GuideID: DefaultID, GuideVersion: 7, GuideSource: SourceOverride}
	if got := s.Nudges(); len(got) != 1 || got[0] != want || s.Notice() != "" {
		t.Fatalf("start nudges = %+v, notice = %q", got, s.Notice())
	}
	s.Compacted()
	resumed := s.Take(prof)
	if got := s.Nudges(); resumed != core || len(got) != 1 || got[0] != want {
		t.Fatal("missing core delivery after compaction")
	}
	if s.Take(prof) != "" || len(s.Nudges()) != 0 {
		t.Fatal("repeated a delivery")
	}

	path := filepath.Join(t.TempDir(), "coach.md")
	body := strings.Replace(string(liveDoc(t, "7", "Local rules")), "guide: default", "guide: local", 1)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UseGuide(s.StateDir, path); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"a", "b", "c"} {
		s.Observe(Call{Tool: "Edit", Input: in, Edit: true})
	}
	fail := Call{Tool: "Bash", Input: "x", Failed: true}
	s.Observe(fail, fail, fail)
	output := s.Resume(prof)
	got := s.Nudges()
	var parts []string
	for _, n := range got {
		if n.GuideID != "local" || n.GuideSource != SourceOverride || n.GuideVersion != 7 || n.Text == "" {
			t.Fatalf("bad delivery: %+v", n)
		}
		parts = append(parts, n.Text)
	}
	if len(got) != 3 || got[0].Kind != kindCore || got[1].Kind != kindBigTurn || got[2].Kind != kindFail || strings.Join(parts, "\n\n") != output {
		t.Fatalf("nudges do not reconstruct output: %+v", got)
	}
	if got[2].Tool != "Bash" || got[2].Count != 3 || !strings.Contains(got[2].Text, "Terma coach, repeated tool failures") || !strings.Contains(got[1].Text, MuteHint) {
		t.Fatalf("missing rendered details: %+v", got)
	}
}

func TestMissingNudgeSectionSkipsOnlyThatNudge(t *testing.T) {
	s := serverSession(t)
	body := strings.Replace(string(liveDoc(t, "4", "SERVER")), "section: nudge-fail", "section: unused", 1)
	publishGuide(t, s.StateDir, guideEnvelope(firstAccount, []byte(body)))
	s.Start(prof)
	fail := Call{Tool: "Bash", Input: "test", Failed: true}
	if out := s.Tool(prof, nil, []Call{fail, fail, fail}, false); out != "" || len(s.Nudges()) != 0 {
		t.Fatalf("missing section delivered: %q, %+v", out, s.Nudges())
	}
	s.update(func(st *state) {
		if st.Hinted || len(st.Sections) != 0 || st.LastNudge != "" || len(st.Pending) != 0 {
			t.Fatalf("skipped nudge changed delivery state: %+v", st)
		}
		st.Pending = []pending{{Kind: kindFail}, {Kind: kindLoop, Tool: "Read", Count: 3}}
	})
	out := s.Take(prof)
	if got := s.Nudges(); len(got) != 1 || got[0].Kind != kindLoop || got[0].Text != out || !strings.Contains(out, MuteHint) {
		t.Fatalf("loop delivery: %q, %+v", out, got)
	}
}

func TestNudgesExcludeOutcomesAndUnsupportedKinds(t *testing.T) {
	s := open(t, t.TempDir())
	s.Stop("> **:: Terma tip:** Sample.", false)
	if got := s.Nudges(); len(got) != 0 {
		t.Fatalf("self-reported line was a delivery: %+v", got)
	}
	s.Start(prof)
	s.update(func(st *state) {
		for _, k := range []string{kindSelf, semconv.TermaNudgeKindBackstop, semconv.TermaNudgeKindDelegate, semconv.TermaNudgeKindBrief} {
			st.Pending = append(st.Pending, pending{Kind: k})
		}
	})
	if text := s.Take(prof); text != "" || len(s.Nudges()) != 0 {
		t.Fatalf("unsupported delivery: %q", text)
	}
}

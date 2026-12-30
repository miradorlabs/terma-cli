package history

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (e *confEnv) transcripts() map[string]string {
	e.t.Helper()
	out := map[string]string{}
	for _, f := range e.discover() {
		if filepath.Ext(f.Path) != ".jsonl" {
			continue
		}
		b, err := os.ReadFile(f.Path)
		if err != nil {
			e.t.Fatal(err)
		}
		out[f.Path] = string(b)
	}
	return out
}

func recordBytes(c *confCapture) []string {
	var out []string
	for _, r := range c.records() {
		out = append(out, r.bytes())
	}
	slices.Sort(out)
	return out
}

func TestATornLastLineCostsOnlyThatLine(t *testing.T) {
	_, srcs := historySources(t)
	drivers := conformanceDrivers()
	for _, src := range srcs {
		if src.Name() == "opencode" {
			continue
		}
		t.Run(src.Name(), func(t *testing.T) {
			e := newConfEnv(t, src, drivers[src.Name()])
			e.drv.session(e, "TT", e.repoA)
			files := e.transcripts()
			if len(files) == 0 {
				t.Fatal("no transcript to cut")
			}
			whole := recordBytes(e.upload(conformanceRoutingState(e.now), []string{src.Name()}))
			if len(whole) == 0 {
				t.Fatal("the whole transcript sent nothing")
			}
			for name, tear := range map[string]func(last string) string{
				"early": func(last string) string { return last[:12] },
				"half":  func(last string) string { return last[:len(last)/2] },
				"NULs":  func(string) string { return strings.Repeat("\x00", 512) },
			} {
				for path, body := range files {
					lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
					e.write(path, strings.TrimRight(body, "\n")+"\n"+tear(lines[len(lines)-1]))
				}
				e.stateDir = t.TempDir()
				if got := recordBytes(e.upload(conformanceRoutingState(e.now), []string{src.Name()})); !slices.Equal(got, whole) {
					t.Errorf("%s: sent %d records, want the same %d as before the torn line", name, len(got), len(whole))
				}
			}
		})
	}
}

func TestATornCodexTranscriptThatGrowsIsSentOnce(t *testing.T) {
	_, srcs := historySources(t)
	src := srcs[slices.IndexFunc(srcs, func(s agents.HistorySource) bool { return s.Name() == "codex" })]
	e := newConfEnv(t, src, conformanceDrivers()["codex"])
	id := confUUID("codex", "TG", 1)
	r := newCodexConfRollout(e).meta(id, e.repoA, nil).turn("turn-1", e.repoA).user("CNRYFIRST").usage(11)
	r.write(e, id)
	var path, first string
	for path, first = range e.transcripts() {
	}
	r.user("CNRYSECOND").usage(23).write(e, id)
	full := e.transcripts()[path]
	torn := full[:len(first)+(len(full)-len(first))/4]

	c := newConfCapture(t)
	upload := func(body string, written, now time.Time) (Summary, string) {
		t.Helper()
		e.write(path, body)
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
		opts := uploadOpts(e.stateDir, conformanceRoutingState(e.now), c.srv, now, src)
		opts.Filter, opts.ConsentFor, opts.Transport.Compress = confFilter(), selectedAgents("codex"), false
		sum, err := Upload(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		return sum, c.raw("")
	}
	count := func(raw string) [2]int {
		return [2]int{strings.Count(raw, "CNRYFIRST"), strings.Count(raw, "CNRYSECOND")}
	}

	sum, raw := upload(torn, e.now.Add(-time.Minute), e.now)
	if sum.SkippedSessions[SkipActive] != 1 || raw != "" {
		t.Fatalf("a transcript still being written: %+v, sent %d bytes; want it left for later", sum.SkippedSessions, len(raw))
	}
	sum, raw = upload(full, e.now, e.now.Add(3*time.Hour))
	once := count(raw)
	if sum.SentSessions != 1 || once[0] == 0 || once[1] != once[0] {
		t.Fatalf("the finished transcript sent %v (%+v), want both prompts", once, sum)
	}

	e.stateDir, c = t.TempDir(), newConfCapture(t)
	sum, raw = upload(torn, e.now, e.now.Add(3*time.Hour))
	if sum.SentSessions != 1 || count(raw) != [2]int{once[0], 0} || sum.ChangedSinceUpload != 0 {
		t.Fatalf("the torn transcript sent %v (%+v), want the first prompt only", count(raw), sum)
	}
	sum, raw = upload(full, e.now.Add(4*time.Hour), e.now.Add(8*time.Hour))
	if sum.SentSessions != 0 || count(raw) != [2]int{once[0], 0} || sum.SkippedSessions[SkipAlreadyDone] != 1 || sum.ChangedSinceUpload != 1 {
		t.Fatalf("a repeat of the grown transcript sent %v (%+v), want nothing twice and the change counted", count(raw), sum)
	}
}

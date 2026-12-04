package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestAntigravitySummariesDBRawSummaryAndColumnFallbacks(t *testing.T) {
	g := newHistoryRig(t)
	raw, column := gitRepo(t), gitRepo(t)
	d := g.summariesDB(g.appData)
	d.put(histA, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(raw)}, parentID: histC, agentName: "from-raw"}), []string{column}, histB, "from-column")
	d.put(histB, encodeSummary(antigravitySummary{}), []string{column}, histC, "from-column")
	d.put(histC, []byte{0x0a, 0xff, 0xff}, []string{column}, "", "")
	d.exec("INSERT INTO conversation_summaries (conversation_id, last_modified_time, workspace_uris, last_user_input_time) VALUES (?, '2026-12-01', 'not json', '2026-12-01')", "d4d4d4d4-0000-4000-8000-000000000004")

	ids := []string{histA, histB, histC, "d4d4d4d4-0000-4000-8000-000000000004", "e5e5e5e5-0000-4000-8000-000000000005"}
	got, err := readAntigravitySummariesDB(context.Background(), d.path, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Errorf("read %d summaries, want 4 without the id the table lacks: %+v", len(got), got)
	}
	for id, want := range map[string]struct {
		cwd, parent, agent string
		placed             bool
	}{
		histA:                                  {raw, histC, "from-raw", true},
		histB:                                  {column, histC, "from-column", true},
		histC:                                  {column, "", "", true},
		"d4d4d4d4-0000-4000-8000-000000000004": {"", "", "", false},
	} {
		s := got[id]
		place, placed := resolveSummaryWorkspace(s)
		if place.cwd != want.cwd || placed != want.placed || s.parentID != want.parent || s.agentName != want.agent {
			t.Errorf("%s = %q placed %v parent %q agent %q, want %+v", id, place.cwd, placed, s.parentID, s.agentName, want)
		}
	}
}

func TestAntigravitySummariesDBUnreadableMarksSessionsUnreadable(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, g *historyRig) bool{
		"not a database": func(t *testing.T, g *historyRig) bool {
			return os.WriteFile(filepath.Join(g.appData, antigravitySummariesDBName), []byte("not a database at all, just text that is long enough"), 0o644) == nil
		},
		"a symlinked database": func(t *testing.T, g *historyRig) bool {
			outside := g.summariesDB(t.TempDir())
			outside.put(histA, nil, []string{gitRepo(t)}, "", "")
			outside.close()
			return os.Symlink(outside.path, filepath.Join(g.appData, antigravitySummariesDBName)) == nil
		},
		"a symlinked WAL": func(t *testing.T, g *historyRig) bool {
			d := g.summariesDB(g.appData)
			d.put(histA, nil, []string{gitRepo(t)}, "", "")
			d.close()
			_ = os.Remove(d.path + "-wal")
			return os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), d.path+"-wal") == nil
		},
		"a database that is a folder": func(t *testing.T, g *historyRig) bool {
			return os.Mkdir(filepath.Join(g.appData, antigravitySummariesDBName), 0o755) == nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newHistoryRig(t)
			g.conversation(histA, replyLine(0))
			g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(gitRepo(t))}})
			if !setup(t, g) {
				t.Skip("cannot build this here")
			}
			want := filepath.Join(g.appData, antigravitySummariesDBName)
			if f := g.discover()[histA]; f.CompanionReadError != want {
				t.Errorf("CompanionReadError = %q, want %q", f.CompanionReadError, want)
			}
			f := agents.HistoryFile{SourceSystem: "antigravity", SessionID: histA, Path: filepath.Join(g.appData, "brain", histA, ".system_generated", "logs", antigravityTranscriptName)}
			if err := (Agent{}).ReadHistory(context.Background(), f, agents.HistoryReadOptions{}, func(agents.HistorySegment) error { return nil }); err == nil {
				t.Error("ReadHistory sent a session whose summaries it could not read")
			}
		})
	}
}

func TestAntigravitySummariesDBWithoutTheTableFallsBackToThePB(t *testing.T) {
	g := newHistoryRig(t)
	repo := gitRepo(t)
	g.conversation(histA, replyLine(0))
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(repo)}})
	g.summariesDB(g.appData, "CREATE TABLE something_else (x TEXT)").close()
	if seg := g.placed(histA); seg.Cwd != repo {
		t.Errorf("placed at %q, want the pb's %s", seg.Cwd, repo)
	}
}

func TestAntigravitySummariesPBErrorOnlyBlocksSessionsTheDBLacks(t *testing.T) {
	g := newHistoryRig(t)
	repo := gitRepo(t)
	g.conversation(histA, replyLine(0))
	g.conversation(histB, replyLine(0))
	g.summariesDB(g.appData).put(histA, nil, []string{repo}, "", "")
	pb := filepath.Join(g.appData, antigravitySummariesName)
	if err := os.WriteFile(pb, []byte{0x0a, 0xff, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	got := g.discover()
	if got[histA].CompanionReadError != "" || got[histB].CompanionReadError != pb {
		t.Errorf("A unreadable %q, B unreadable %q; want only B, on %s", got[histA].CompanionReadError, got[histB].CompanionReadError, pb)
	}
	if seg := g.placed(histA); seg.Cwd != repo {
		t.Errorf("A placed at %q, want %s", seg.Cwd, repo)
	}
}

func TestAntigravitySummariesDBRowWithoutAWorkspaceFallsBackToThePB(t *testing.T) {
	g := newHistoryRig(t)
	repo := gitRepo(t)
	g.conversation(histA, replyLine(0))
	g.conversation(histB, replyLine(0))
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(repo)}})
	g.summary(histB, antigravitySummary{agentName: "from-pb"})
	d := g.summariesDB(g.appData)
	d.put(histA, encodeSummary(antigravitySummary{parentID: histB}), nil, "", "")
	d.put(histB, nil, nil, histA, "from-db")
	d.put(histC, nil, nil, histA, "from-db")
	d.exec(`UPDATE conversation_summaries SET workspace_uris = '[""]' WHERE conversation_id = ?`, histC)
	g.summary(histC, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(repo)}, agentName: "from-pb"})
	if seg := g.placed(histA); seg.Cwd != repo {
		t.Errorf("A placed at %q, want the pb's %s", seg.Cwd, repo)
	}
	if f := g.discover()[histA]; f.ParentSessionID != histB {
		t.Errorf("A's parent = %q, want the DB's %s", f.ParentSessionID, histB)
	}
	s, _, err := readAntigravitySummaries(context.Background(), g.appData, []string{histC}).lookup(histC)
	if place, ok := resolveSummaryWorkspace(s); err != nil || !ok || place.cwd != repo || s.parentID != histA || s.agentName != "from-db" {
		t.Errorf("C = %+v, %v; want the pb's workspace for an empty URI list, with the DB's parent and agent", s, err)
	}
	s, _, err = readAntigravitySummaries(context.Background(), g.appData, []string{histB}).lookup(histB)
	if err != nil || s.agentName != "from-db" || s.parentID != histA {
		t.Errorf("B = %+v, %v; want the DB row, as the pb has no workspace for it either", s, err)
	}
}

func TestAntigravitySummariesDBReadCreatesNoFiles(t *testing.T) {
	g := newHistoryRig(t)
	repo := gitRepo(t)
	g.conversation(histA, replyLine(0))
	d := g.summariesDB(g.appData)
	d.put(histA, nil, []string{repo}, "", "")
	d.close()
	before := dirNames(t, g.appData)
	if slices.ContainsFunc(before, func(n string) bool { return n == antigravitySummariesDBName+"-wal" }) {
		t.Fatalf("the writer left a WAL behind: %v", before)
	}
	if seg := g.placed(histA); seg.Cwd != repo {
		t.Errorf("placed at %q, want %s", seg.Cwd, repo)
	}
	if after := dirNames(t, g.appData); !slices.Equal(before, after) {
		t.Errorf("app data = %v after reading, want %v", after, before)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

package antigravity

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const summariesDDL = "CREATE TABLE `conversation_summaries` (`conversation_id` text,`title` text NOT NULL DEFAULT \"\",`preview` text NOT NULL DEFAULT \"\",`step_count` integer NOT NULL DEFAULT 0,`last_modified_time` datetime NOT NULL,`workspace_uris` text NOT NULL,`status` text NOT NULL DEFAULT \"\",`source` text NOT NULL DEFAULT \"\",`project_id` text NOT NULL DEFAULT \"\",`agent_name` text NOT NULL DEFAULT \"\",`parent_conversation_id` text NOT NULL DEFAULT \"\",`nesting_depth` integer NOT NULL DEFAULT 0,`battle_id` text NOT NULL DEFAULT \"\",`winning_conversation_id` text NOT NULL DEFAULT \"\",`not_fully_idle` numeric NOT NULL DEFAULT false,`killed` numeric NOT NULL DEFAULT false,`last_user_input_time` datetime NOT NULL,`last_user_input_step_index` integer NOT NULL DEFAULT -1,`app_data_dir` text NOT NULL DEFAULT \"\",`raw_summary` blob,`group_id` text NOT NULL DEFAULT \"\",PRIMARY KEY (`conversation_id`))"

type summariesDB struct {
	t    *testing.T
	path string
	db   *sql.DB
}

func (g *historyRig) summariesDB(appData string, ddl ...string) *summariesDB {
	g.t.Helper()
	path := filepath.Join(appData, "conversation_summaries.db")
	dsn := (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/"), RawQuery: "_pragma=journal_mode(wal)&_pragma=wal_autocheckpoint(0)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		g.t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	d := &summariesDB{t: g.t, path: path, db: db}
	g.t.Cleanup(d.close)
	if len(ddl) == 0 {
		ddl = []string{summariesDDL}
	}
	for _, q := range ddl {
		d.exec(q)
	}
	return d
}

func (d *summariesDB) exec(q string, args ...any) {
	d.t.Helper()
	if _, err := d.db.Exec(q, args...); err != nil {
		d.t.Fatal(err)
	}
}

func (d *summariesDB) put(id string, raw []byte, folders []string, parent, agent string) {
	d.t.Helper()
	uris := []string{}
	for _, f := range folders {
		uris = append(uris, fileURI(f))
	}
	list, err := json.Marshal(uris)
	if err != nil {
		d.t.Fatal(err)
	}
	d.exec("INSERT OR REPLACE INTO conversation_summaries (conversation_id, last_modified_time, workspace_uris, parent_conversation_id, agent_name, last_user_input_time, raw_summary) VALUES (?, '2026-12-01 00:00:00', ?, ?, ?, '2026-12-01 00:00:00', ?)",
		id, string(list), parent, agent, raw)
}

func (d *summariesDB) close() {
	if d.db != nil {
		_ = d.db.Close()
		d.db = nil
	}
}

func (g *historyRig) placed(id string) agents.HistorySegment {
	g.t.Helper()
	segs := g.readSegments(id, agents.HistoryReadOptions{})
	if len(segs) != 1 {
		g.t.Fatalf("%s: %d segments, want 1", id, len(segs))
	}
	return segs[0]
}

func gitRepo(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "repo")
}

func TestAntigravitySummariesDBPlacesSessionsWithoutThePB(t *testing.T) {
	g := newHistoryRig(t)
	repo, other := gitRepo(t), gitRepo(t)
	g.conversation(histA, replyLine(0))
	g.conversation(histB, replyLine(0))
	d := g.summariesDB(g.appData)
	d.put(histA, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(repo)}}), []string{other}, "", "")
	d.put(histB, nil, []string{other}, histA, "research")

	if _, err := os.Lstat(filepath.Join(g.appData, antigravitySummariesName)); !os.IsNotExist(err) {
		t.Fatalf("the pb should be absent: %v", err)
	}
	got := g.discover()
	if got[histB].ParentSessionID != histA || got[histA].CompanionReadError != "" {
		t.Errorf("discovered %+v, want %s as %s's parent and nothing unreadable", got, histA, histB)
	}
	if seg := g.placed(histA); seg.Cwd != repo || seg.FallbackRepoURL != repoWorkspace(repo).repoURL || seg.FallbackBranch != "main" {
		t.Errorf("A placed at %q %q %q, want the raw summary's workspace %s", seg.Cwd, seg.FallbackRepoURL, seg.FallbackBranch, repo)
	}
	if seg := g.placed(histB); seg.Cwd != other {
		t.Errorf("B placed at %q, want the workspace_uris column's %s", seg.Cwd, other)
	}
}

func TestAntigravitySummariesDBSeesSessionsStillInTheWAL(t *testing.T) {
	g := newHistoryRig(t)
	repo, later := gitRepo(t), gitRepo(t)
	g.conversation(histA, replyLine(0))
	g.conversation(histB, replyLine(0))
	d := g.summariesDB(g.appData)
	d.put(histA, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(repo)}}), nil, "", "")
	if seg := g.placed(histA); seg.Cwd != repo {
		t.Fatalf("A placed at %q, want %s", seg.Cwd, repo)
	}
	before, err := os.Stat(d.path)
	if err != nil {
		t.Fatal(err)
	}
	d.put(histB, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(later)}, parentID: histA}), nil, "", "")
	after, err := os.Stat(d.path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("the main database changed (%d -> %d bytes): the write was checkpointed, so this proves nothing", before.Size(), after.Size())
	}
	if wal, err := os.Stat(d.path + "-wal"); err != nil || wal.Size() == 0 {
		t.Fatalf("the WAL should hold the write: %v", err)
	}
	if got := g.discover(); got[histB].ParentSessionID != histA {
		t.Errorf("B = %+v, want %s as its parent from the WAL", got[histB], histA)
	}
	if seg := g.placed(histB); seg.Cwd != later {
		t.Errorf("B placed at %q, want %s from the WAL", seg.Cwd, later)
	}
}

func TestAntigravitySummariesDBWinsOverAStalePB(t *testing.T) {
	g := newHistoryRig(t)
	moved, stale, fresh, legacy := gitRepo(t), gitRepo(t), gitRepo(t), gitRepo(t)
	g.conversation(histA, replyLine(0))
	g.conversation(histB, replyLine(0))
	g.conversation(histC, replyLine(0))
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(stale)}})
	g.summary(histC, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(legacy)}})
	d := g.summariesDB(g.appData)
	d.put(histA, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(moved)}}), nil, "", "")
	d.put(histB, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(fresh)}}), nil, "", "")

	for id, want := range map[string]string{histA: moved, histB: fresh, histC: legacy} {
		if seg := g.placed(id); seg.Cwd != want {
			t.Errorf("%s placed at %q, want %s", id, seg.Cwd, want)
		}
	}
}

func TestAntigravitySummariesDBInT3ProviderHomes(t *testing.T) {
	g := newHistoryRig(t)
	repo := gitRepo(t)
	t3 := g.t3AppData("antigravity", "abc")
	g.conversationIn(t3, histA, replyLine(0))
	g.summariesDB(t3).put(histA, nil, []string{repo}, "", "")
	if seg := g.placed(histA); seg.Cwd != repo {
		t.Errorf("placed at %q, want %s", seg.Cwd, repo)
	}
}

package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

const (
	histA = "a1a1a1a1-0000-4000-8000-000000000001"
	histB = "b2b2b2b2-0000-4000-8000-000000000002"
	histC = "c3c3c3c3-0000-4000-8000-000000000003"
)

func TestAntigravityHistoryDiscoversEveryHomeAndKeepsTheNewestCopy(t *testing.T) {
	g := newHistoryRig(t)
	t3 := g.t3AppData("antigravity", "abc")
	older := g.conversation(histA, resultLine(0))
	newer := g.conversationIn(t3, histA, resultLine(0))
	g.conversationIn(t3, histB, resultLine(0))
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(older, past, past); err != nil {
		t.Fatal(err)
	}
	g.summaryIn(t3, histB, antigravitySummary{parentID: histA, agentName: "research"})
	providers := filepath.Join(g.home, "t3", "userdata", "providers")
	if err := os.WriteFile(filepath.Join(providers, ".DS_Store"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(providers, "antigravity", "stray"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(providers, "locked")
	if err := os.MkdirAll(filepath.Join(locked, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	got := g.discover()
	if len(got) != 2 {
		t.Fatalf("discovered %d sessions, want 2: %+v", len(got), got)
	}
	if got[histA].Path != newer {
		t.Errorf("kept %s, want the newer copy %s", got[histA].Path, newer)
	}
	if got[histB].ParentSessionID != histA || got[histB].OneWayParent {
		t.Errorf("child = %+v, want a two-way link to %s", got[histB], histA)
	}
	if got[histA].SourceSystem != "antigravity" {
		t.Errorf("source = %q", got[histA].SourceSystem)
	}
}

func TestAntigravityHistoryIgnoresLinksBadNamesAndEmptyFolders(t *testing.T) {
	g := newHistoryRig(t)
	target := g.conversation(histA, resultLine(0))
	brain := filepath.Join(g.appData, "brain")
	if err := os.Symlink(filepath.Join(brain, histA), filepath.Join(brain, histB)); err != nil {
		t.Skip("no symlinks here")
	}
	linked := filepath.Join(brain, histC, ".system_generated", "logs")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linked, antigravityTranscriptName)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(brain, "not a valid id!"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(brain, "d4d4d4d4-0000-4000-8000-000000000004"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := g.discover()
	if len(got) != 1 || got[histA].Path != target {
		t.Fatalf("discovered %+v, want only the target transcript", got)
	}
}

func TestAntigravityHistoryUnreadableSessionIsNeverOutsideSince(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs unix permissions as a regular user")
	}
	g := newHistoryRig(t)
	g.conversation(histA, resultLine(0))
	generated := filepath.Join(g.appData, "brain", histA, ".system_generated")
	if err := os.Chmod(generated, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(generated, 0o755) })
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Since: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].CompanionReadError == "" || files[0].OutsideSince || !files[0].ModTime.IsZero() {
		t.Fatalf("files = %+v, want one unreadable session inside the window", files)
	}
}

func TestAntigravityHistoryCorruptSummariesMarkEverySessionUnreadable(t *testing.T) {
	g := newHistoryRig(t)
	g.conversation(histA, resultLine(0))
	g.conversation(histB, resultLine(0))
	if err := os.WriteFile(filepath.Join(g.appData, antigravitySummariesName), []byte{0x0a, 0xff, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	for id, f := range g.discover() {
		if f.CompanionReadError != filepath.Join(g.appData, antigravitySummariesName) {
			t.Errorf("%s: CompanionReadError = %q", id, f.CompanionReadError)
		}
	}
}

func TestParseFileURI(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "with space")
	for _, tc := range []struct{ uri, want string }{
		{fileURI(abs), abs},
		{"file://LOCALHOST" + filepath.ToSlash(abs), abs},
		{"file://example.com/x", ""},
		{fileURI(abs) + "?q=1", ""},
		{fileURI(abs) + "#frag", ""},
		{"https://example.com/x", ""},
		{"file:relative/path", ""},
		{"", ""},
	} {
		if got := parseFileURI(tc.uri); got != tc.want {
			t.Errorf("parseFileURI(%q) = %q, want %q", tc.uri, got, tc.want)
		}
	}
	if runtime.GOOS == "windows" {
		if got := parseFileURI("file:///C:/Users/dev/repo"); got != `C:\Users\dev\repo` {
			t.Errorf("windows drive = %q", got)
		}
	}
}

func TestResolveSummaryWorkspace(t *testing.T) {
	a, b := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	acme := "https://github.com/acme/app.git"
	for _, tc := range []struct {
		name string
		ws   []antigravityWorkspace
		want antigravityPlace
		ok   bool
	}{
		{"none", nil, antigravityPlace{}, false},
		{"one", []antigravityWorkspace{{folder: a, repoURL: acme, branch: "main"}}, antigravityPlace{cwd: a, repoURL: acme, branch: "main"}, true},
		{"detached", []antigravityWorkspace{{folder: a, repoURL: acme, branch: "HEAD"}}, antigravityPlace{cwd: a, repoURL: acme}, true},
		{"same origin", []antigravityWorkspace{{folder: a, repoURL: acme}, {folder: b, repoURL: "git@github.com:ACME/app"}}, antigravityPlace{cwd: a, repoURL: acme}, true},
		{"two origins", []antigravityWorkspace{{folder: a, repoURL: acme}, {folder: b, repoURL: "https://github.com/other/app"}}, antigravityPlace{}, false},
		{"local only", []antigravityWorkspace{{folder: a}, {folder: b}}, antigravityPlace{}, false},
		{"unparseable folder", []antigravityWorkspace{{folder: ""}}, antigravityPlace{}, false},
		{"trailing separator", []antigravityWorkspace{{folder: a, repoURL: acme}, {folder: a + string(filepath.Separator), repoURL: acme}}, antigravityPlace{cwd: a, repoURL: acme}, true},
		{"climbs with ..", []antigravityWorkspace{{folder: a + string(filepath.Separator) + "link" + string(filepath.Separator) + "..", repoURL: acme}}, antigravityPlace{}, false},
		{"one folder, two origins", []antigravityWorkspace{{folder: a, repoURL: acme}, {folder: a, repoURL: "https://github.com/other/app"}}, antigravityPlace{}, false},
	} {
		got, ok := resolveSummaryWorkspace(antigravitySummary{workspaces: tc.ws})
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %+v %v, want %+v %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestResolveSummaryWorkspaceChecksEveryFolderOnDisk(t *testing.T) {
	a := hookruntest.InitRepo(t)
	acme := repoWorkspace(a).repoURL
	clone := hookruntest.InitRepo(t)
	if _, err := gitx.Git(t.Context(), clone, "remote", "set-url", "origin", acme); err != nil {
		t.Fatal(err)
	}
	other := hookruntest.InitRepo(t)
	plain := t.TempDir()
	gone := filepath.Join(t.TempDir(), "deleted-worktree")
	links := t.TempDir()
	intoOther, dangling := filepath.Join(links, "into-other"), filepath.Join(links, "dangling")
	symlinks := os.Symlink(other, intoOther) == nil && os.Symlink(filepath.Join(links, "missing"), dangling) == nil
	for _, tc := range []struct {
		name    string
		second  string
		symlink bool
		ok      bool
	}{
		{"another checkout of the same repository", clone, false, true},
		{"a deleted worktree", gone, false, true},
		{"another repository", other, false, false},
		{"outside git", plain, false, false},
		{"a link into another repository", intoOther, true, false},
		{"a dangling link", dangling, true, false},
	} {
		if tc.symlink && !symlinks {
			continue
		}
		for _, order := range [][2]string{{a, tc.second}, {tc.second, a}} {
			ws := []antigravityWorkspace{{folder: order[0], repoURL: acme}, {folder: order[1], repoURL: acme}}
			if _, ok := resolveSummaryWorkspace(antigravitySummary{workspaces: ws}); ok != tc.ok {
				t.Errorf("%s (%s first): placed = %v, want %v", tc.name, filepath.Base(order[0]), ok, tc.ok)
			}
		}
	}
}

func TestAntigravitySummariesReloadWhenRewrittenAndAreRaceFree(t *testing.T) {
	g := newHistoryRig(t)
	path := filepath.Join(g.appData, antigravitySummariesName)
	g.summary(histA, antigravitySummary{agentName: "first"})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			lookup, err := readAntigravitySummariesPB(path)
			if err != nil {
				t.Error(err)
				return
			}
			if s, ok := lookup(histA); !ok || s.agentName == "" {
				t.Errorf("lookup = %+v %v", s, ok)
			}
		})
	}
	wg.Wait()
	later := time.Now().Add(time.Minute)
	g.summary(histA, antigravitySummary{agentName: "second-and-longer"})
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	lookup, err := readAntigravitySummariesPB(path)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := lookup(histA); s.agentName != "second-and-longer" {
		t.Errorf("agentName = %q after a rewrite", s.agentName)
	}
	missing, err := readAntigravitySummariesPB(filepath.Join(g.home, "absent.pb"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := missing(histA); ok {
		t.Error("a missing index named a session")
	}
}

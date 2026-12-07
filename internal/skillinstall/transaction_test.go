package skillinstall

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type staticFetcher struct {
	bundle *SkillBundle
	onRun  func()
}

func (f staticFetcher) Fetch(_ context.Context, _ Source) (*SkillBundle, error) {
	if f.onRun != nil {
		f.onRun()
	}
	return f.bundle, nil
}

func TestMultiTargetRollbackOnActivationFailure(t *testing.T) {
	dir1 := filepath.Join(t.TempDir(), "a1")
	dir2 := filepath.Join(t.TempDir(), "a2")
	if err := os.MkdirAll(filepath.Join(dir1, "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir1, "demo", "SKILL.md"), []byte("old-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldMeta, _ := json.Marshal(agents.ManagedSkillMetadata{
		SchemaVersion:  agents.ManagedSkillMetadataVersion,
		SourceURL:      "https://skills.sh/acme/repo/demo",
		SkillName:      "demo",
		SkillVersionID: "v1",
	})
	if err := os.WriteFile(filepath.Join(dir1, "demo", agents.ManagedSkillMetadataFile), oldMeta, 0o644); err != nil {
		t.Fatal(err)
	}

	bundle := &SkillBundle{
		Files:         []skillFile{{RelPath: "SKILL.md", Mode: 0o644, Content: []byte("new-v2")}},
		CommitSHA:     "0123456789abcdef0123456789abcdef01234567",
		ContentSHA256: "deadbeef",
	}

	inst := &Installer{
		Fetcher: staticFetcher{
			bundle: bundle,
			onRun: func() {
				_ = os.WriteFile(filepath.Join(dir2, "demo"), []byte("race-file"), 0o644)
			},
		},
		Now: func() time.Time { return time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC) },
	}

	_, err := inst.Install(context.Background(), Request{
		Source:    "https://skills.sh/acme/repo/demo",
		VersionID: "v2",
		Targets: []Target{
			{Agent: "agent-a", SkillsDir: dir1, Writable: true},
			{Agent: "agent-b", SkillsDir: dir2, Writable: true},
		},
	})
	if err == nil {
		t.Fatal("expected activation failure on target 2")
	}

	got, readErr := os.ReadFile(filepath.Join(dir1, "demo", "SKILL.md"))
	if readErr != nil || string(got) != "old-v1" {
		t.Fatalf("target 1 was not rolled back cleanly: got=%q err=%v", string(got), readErr)
	}
	entries, err := os.ReadDir(dir1)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".terma-skill-") {
			t.Fatalf("leftover temp dir in target 1: %s", e.Name())
		}
	}
}

func TestInstallRejectsSymlinkRegularFileRelativeAndDuplicateDirs(t *testing.T) {
	base := t.TempDir()
	bundle := &SkillBundle{
		Files: []skillFile{{RelPath: "SKILL.md", Mode: 0o644, Content: []byte("ok")}},
	}
	inst := &Installer{Fetcher: staticFetcher{bundle: bundle}}

	if _, err := inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/acme/repo/demo",
		Targets: []Target{{Agent: "a", SkillsDir: "relative/path", Writable: true}},
	}); err == nil {
		t.Fatal("expected relative SkillsDir to be rejected")
	}

	sharedDir := filepath.Join(base, "shared")
	if _, err := inst.Install(context.Background(), Request{
		Source: "https://skills.sh/acme/repo/demo",
		Targets: []Target{
			{Agent: "a", SkillsDir: sharedDir, Writable: true},
			{Agent: "b", SkillsDir: sharedDir, Writable: true},
		},
	}); err == nil {
		t.Fatal("expected duplicate SkillsDir to be rejected")
	}

	symDir := filepath.Join(base, "sym")
	if err := os.MkdirAll(symDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(symDir, "demo")); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/acme/repo/demo",
		Force:   true,
		Targets: []Target{{Agent: "a", SkillsDir: symDir, Writable: true}},
	}); err == nil {
		t.Fatal("expected symlink destination to be rejected even with --force")
	}

	fileDir := filepath.Join(base, "file")
	if err := os.MkdirAll(fileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fileDir, "demo"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/acme/repo/demo",
		Force:   true,
		Targets: []Target{{Agent: "a", SkillsDir: fileDir, Writable: true}},
	}); err == nil {
		t.Fatal("expected regular file destination to be rejected even with --force")
	}
}

func TestInstallForceCleansUpReadOnlyUnmanagedSubdirAndChecksRedirectPort(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skills")
	roSub := filepath.Join(dir, "demo", "nested")
	if err := os.MkdirAll(roSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roSub, "keep.txt"), []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roSub, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roSub, 0o755) })

	bundle := &SkillBundle{
		Files: []skillFile{{RelPath: "SKILL.md", Mode: 0o644, Content: []byte("fresh")}},
	}
	inst := &Installer{Fetcher: staticFetcher{bundle: bundle}}
	if _, err := inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/acme/repo/demo",
		Force:   true,
		Targets: []Target{{Agent: "a", SkillsDir: dir, Writable: true}},
	}); err != nil {
		t.Fatalf("force install failed: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".terma-skill-backup-") {
			t.Fatalf("leftover backup dir %s", e.Name())
		}
	}

	client := newSafeHTTPClient()
	u, _ := url.Parse("https://codeload.github.com:8443/acme/repo/tar.gz/HEAD")
	if err := client.CheckRedirect(&http.Request{URL: u}, []*http.Request{{}}); err == nil {
		t.Fatal("expected non-443 redirect port to be rejected")
	}
}

func TestGitHubFetcherHandlesHTTPErrorsAndCorruptArchive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/acme/missing/tar.gz/HEAD":
			http.NotFound(w, r)
		case "/acme/corrupt/tar.gz/HEAD":
			_, _ = w.Write([]byte("not-a-gzip"))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	fetcher := &GitHubBundleFetcher{Client: srv.Client(), ArchiveBaseURL: srv.URL}

	missing, _ := ParseSource("acme/missing/demo", "")
	if _, err := fetcher.Fetch(context.Background(), missing); err == nil {
		t.Fatal("expected 404 error")
	}

	corrupt, _ := ParseSource("acme/corrupt/demo", "")
	if _, err := fetcher.Fetch(context.Background(), corrupt); err == nil {
		t.Fatal("expected corrupt gzip error")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fetcher.Fetch(ctx, missing); err == nil {
		t.Fatal("expected canceled context error")
	}
}

func TestInstallRequiresForceWhenReplacingManagedSkillFromDifferentSource(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	claudeDir := filepath.Join(root, "claude", "skills")
	b := &SkillBundle{
		Files:         []skillFile{{RelPath: "SKILL.md", Mode: 0o644, Content: []byte("# handoff\n")}},
		ContentSHA256: "abc",
	}
	inst := &Installer{Fetcher: staticFetcher{bundle: b}}

	_, err := inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/owner-a/repo-a/claude-handoff",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	})
	if err != nil {
		t.Fatalf("initial install: %v", err)
	}

	_, err = inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/owner-b/repo-b/claude-handoff",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	})
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected --force requirement for cross-source replacement, got %v", err)
	}

	_, err = inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/owner-b/repo-b/claude-handoff",
		Force:   true,
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	})
	if err != nil {
		t.Fatalf("expected --force cross-source replacement to succeed, got %v", err)
	}
}

func TestInstallSweepsStaleStageAndRestoresStaleBackup(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	claudeDir := filepath.Join(root, "claude", "skills")
	staleStage := filepath.Join(claudeDir, agents.ManagedSkillTempPrefix+"stage-old")
	staleBackup := filepath.Join(claudeDir, agents.ManagedSkillTempPrefix+"backup-old")
	oldCopy := filepath.Join(staleBackup, "old")
	if err := os.MkdirAll(staleStage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(oldCopy, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldCopy, "SKILL.md"), []byte("# previous\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	meta := `{"schema_version":1,"source_url":"https://skills.sh/owner-a/repo-a/claude-handoff","skill_name":"claude-handoff"}`
	if err := os.WriteFile(filepath.Join(oldCopy, agents.ManagedSkillMetadataFile), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(staleStage, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(staleBackup, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	sweepStaleTempDirs(claudeDir, "claude-handoff", time.Now())
	if _, err := os.Stat(staleStage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale stage dir removed, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "claude-handoff", "SKILL.md")); err != nil {
		t.Fatalf("expected stale backup restored to dest, got %v", err)
	}
}

package skillinstall

import (
	"bytes"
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

	now := time.Now()
	recoverStaleBackups(claudeDir, "claude-handoff", now, nil)
	cleanupStaleTempDirs(claudeDir, "claude-handoff", now, nil)
	if _, err := os.Stat(staleStage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale stage dir removed, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "claude-handoff", "SKILL.md")); err != nil {
		t.Fatalf("expected stale backup restored to dest, got %v", err)
	}
}

func TestInstallRecoversUnmanagedAndCrossSkillBackupsAndCleansLeftoverBackups(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	claudeDir := filepath.Join(root, "claude", "skills")
	baseTime := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	oldTime := baseTime.Add(-2 * time.Hour)

	unmanagedBackup := filepath.Join(claudeDir, agents.ManagedSkillTempPrefix+"backup-unmanaged")
	if err := os.MkdirAll(filepath.Join(unmanagedBackup, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unmanagedBackup, backupTargetFile), []byte("demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unmanagedBackup, "old", "SKILL.md"), []byte("# user unmanaged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(unmanagedBackup, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	otherBackup := filepath.Join(claudeDir, agents.ManagedSkillTempPrefix+"backup-other")
	if err := os.MkdirAll(filepath.Join(otherBackup, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherBackup, backupTargetFile), []byte("other-skill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherBackup, "old", "SKILL.md"), []byte("# other skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(otherBackup, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	alreadyDest := filepath.Join(claudeDir, "already-present")
	if err := os.MkdirAll(alreadyDest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alreadyDest, "SKILL.md"), []byte("# live\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	leftoverBackup := filepath.Join(claudeDir, agents.ManagedSkillTempPrefix+"backup-leftover")
	if err := os.MkdirAll(filepath.Join(leftoverBackup, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftoverBackup, backupTargetFile), []byte("already-present\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftoverBackup, "old", "SKILL.md"), []byte("# stale old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(leftoverBackup, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	unknownBackup := filepath.Join(claudeDir, agents.ManagedSkillTempPrefix+"backup-unknown")
	if err := os.MkdirAll(filepath.Join(unknownBackup, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unknownBackup, "old", "SKILL.md"), []byte("# mystery\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(unknownBackup, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	bundle := &SkillBundle{
		Files:         []skillFile{{RelPath: "SKILL.md", Mode: 0o644, Content: []byte("# fresh\n")}},
		ContentSHA256: "abc",
	}
	inst := &Installer{
		Fetcher: staticFetcher{bundle: bundle},
		Now:     func() time.Time { return baseTime },
	}

	var warnBuf bytes.Buffer
	_, err := inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/acme/repo/demo",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
		Warn:    &warnBuf,
	})
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected --force error after restoring unmanaged backup, got %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(claudeDir, "demo", "SKILL.md")); err != nil || string(data) != "# user unmanaged\n" {
		t.Fatalf("expected unmanaged demo restored, got %q err=%v", string(data), err)
	}
	if data, err := os.ReadFile(filepath.Join(claudeDir, "other-skill", "SKILL.md")); err != nil || string(data) != "# other skill\n" {
		t.Fatalf("expected cross-skill backup restored, got %q err=%v", string(data), err)
	}
	if _, err := os.Stat(leftoverBackup); err != nil {
		t.Fatalf("expected leftover backup untouched when validation fails, got %v", err)
	}
	if !strings.Contains(warnBuf.String(), "unidentifiable stale skill backup") {
		t.Fatalf("expected warning for unidentifiable backup, got %q", warnBuf.String())
	}

	_, err = inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/acme/repo/demo",
		Force:   true,
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
		Warn:    &warnBuf,
	})
	if err != nil {
		t.Fatalf("force install failed: %v", err)
	}
	if _, err := os.Stat(leftoverBackup); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected stale leftover backup cleaned up when dest exists, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(unknownBackup, "old", "SKILL.md")); err != nil {
		t.Fatalf("expected unidentifiable backup preserved, got %v", err)
	}
}

func TestInstallAllowsCanonicalAndLegacySourceURLForms(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	claudeDir := filepath.Join(root, "claude", "skills")
	bundle := &SkillBundle{
		Files:         []skillFile{{RelPath: "SKILL.md", Mode: 0o644, Content: []byte("# pdf\n")}},
		ContentSHA256: "pdfsha",
	}
	inst := &Installer{
		Fetcher: staticFetcher{bundle: bundle},
		Now:     func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) },
	}

	res1, err := inst.Install(context.Background(), Request{
		Source:  "anthropics/skills/pdf",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	})
	if err != nil {
		t.Fatalf("first install failed: %v", err)
	}
	if res1.SourceURL != "https://skills.sh/anthropics/skills/pdf" {
		t.Fatalf("SourceURL = %q, want canonical skill URL", res1.SourceURL)
	}

	res2, err := inst.Install(context.Background(), Request{
		Source:  "anthropics/skills",
		Skill:   "pdf",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	})
	if err != nil {
		t.Fatalf("re-install with repo + --skill failed: %v", err)
	}
	if res2.SourceURL != "https://skills.sh/anthropics/skills/pdf" {
		t.Fatalf("SourceURL = %q, want canonical skill URL", res2.SourceURL)
	}

	legacyMeta := `{"schema_version":1,"source_url":"https://skills.sh/anthropics/skills","skill_name":"pdf"}`
	if err := os.WriteFile(filepath.Join(claudeDir, "pdf", agents.ManagedSkillMetadataFile), []byte(legacyMeta), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/anthropics/skills/pdf",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	}); err != nil {
		t.Fatalf("re-install over legacy repo-level metadata failed: %v", err)
	}

	resWWW, err := inst.Install(context.Background(), Request{
		Source:  "https://www.skills.sh/anthropics/skills/pdf",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	})
	if err != nil {
		t.Fatalf("re-install with www.skills.sh failed: %v", err)
	}
	if resWWW.SourceURL != "https://skills.sh/anthropics/skills/pdf" {
		t.Fatalf("SourceURL = %q, want canonical skill URL", resWWW.SourceURL)
	}

	if _, err := inst.Install(context.Background(), Request{
		Source:  "https://evil.skills.sh/anthropics/skills/pdf",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	}); err == nil || !strings.Contains(err.Error(), "unsupported skill source host") {
		t.Fatalf("expected unsupported host error for subdomain, got %v", err)
	}

	if _, err := inst.Install(context.Background(), Request{
		Source:  "https://skills.sh/evil/skills/pdf",
		Targets: []Target{{Agent: "claude", SkillsDir: claudeDir, Writable: true}},
	}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected --force error for different owner, got %v", err)
	}
}

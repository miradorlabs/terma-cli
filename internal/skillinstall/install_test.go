package skillinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type tarItem struct {
	name     string
	content  string
	typeflag byte
	linkname string
	mode     int64
}

func buildTarGz(t *testing.T, items []tarItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, item := range items {
		mode := item.mode
		if mode == 0 {
			mode = 0o644
		}
		typeflag := item.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     item.name,
			Mode:     mode,
			Size:     int64(len(item.content)),
			Typeflag: typeflag,
			Linkname: item.linkname,
		}
		if typeflag != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typeflag == tar.TypeReg && len(item.content) > 0 {
			if _, err := tw.Write([]byte(item.content)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseSourceValidation(t *testing.T) {
	t.Parallel()

	valid := []struct {
		rawSource string
		rawSkill  string
		wantOwner string
		wantRepo  string
		wantSkill string
		wantURL   string
	}{
		{
			rawSource: "https://skills.sh/vercel-labs/skills/find-skills",
			rawSkill:  "",
			wantOwner: "vercel-labs",
			wantRepo:  "skills",
			wantSkill: "find-skills",
			wantURL:   "https://skills.sh/vercel-labs/skills/find-skills",
		},
		{
			rawSource: "https://skills.sh/terma/handoff-pack",
			rawSkill:  "handoff-pack",
			wantOwner: "terma",
			wantRepo:  "handoff-pack",
			wantSkill: "handoff-pack",
			wantURL:   "https://skills.sh/terma/handoff-pack/handoff-pack",
		},
		{
			rawSource: "https://www.skills.sh/vercel-labs/skills/find-skills",
			rawSkill:  "",
			wantOwner: "vercel-labs",
			wantRepo:  "skills",
			wantSkill: "find-skills",
			wantURL:   "https://skills.sh/vercel-labs/skills/find-skills",
		},
		{
			rawSource: "https://WWW.SKILLS.SH/terma/handoff-pack",
			rawSkill:  "handoff-pack",
			wantOwner: "terma",
			wantRepo:  "handoff-pack",
			wantSkill: "handoff-pack",
			wantURL:   "https://skills.sh/terma/handoff-pack/handoff-pack",
		},
		{
			rawSource: "acme/agent-skills",
			rawSkill:  "review-pr",
			wantOwner: "acme",
			wantRepo:  "agent-skills",
			wantSkill: "review-pr",
			wantURL:   "https://skills.sh/acme/agent-skills/review-pr",
		},
	}
	for _, tc := range valid {
		got, err := ParseSource(tc.rawSource, tc.rawSkill)
		if err != nil {
			t.Fatalf("ParseSource(%q, %q) unexpected error: %v", tc.rawSource, tc.rawSkill, err)
		}
		if got.Owner != tc.wantOwner || got.Repo != tc.wantRepo || got.Skill != tc.wantSkill || got.CanonicalURL != tc.wantURL {
			t.Fatalf("ParseSource(%q, %q) = %+v, want owner=%q repo=%q skill=%q url=%q",
				tc.rawSource, tc.rawSkill, got, tc.wantOwner, tc.wantRepo, tc.wantSkill, tc.wantURL)
		}
	}

	invalid := []struct {
		rawSource string
		rawSkill  string
	}{
		{"", "pdf"},
		{"http://skills.sh/acme/repo/pdf", ""},
		{"http://www.skills.sh/acme/repo/pdf", ""},
		{"https://example.com/acme/repo/pdf", ""},
		{"https://evil.skills.sh/acme/repo/pdf", ""},
		{"https://www.skills.sh.evil.com/acme/repo/pdf", ""},
		{"https://skills.sh:443/acme/repo/pdf", ""},
		{"https://user@skills.sh/acme/repo/pdf", ""},
		{"https://skills.sh/acme/repo/pdf?x=1", ""},
		{"https://skills.sh/acme/repo/pdf#frag", ""},
		{"https://skills.sh/acme", "pdf"},
		{"https://skills.sh/acme/repo", ""},
		{"https://skills.sh/acme/repo/a/b", ""},
		{"https://skills.sh/../repo/pdf", ""},
		{"acme/repo", "../escape"},
		{"acme/repo", ".hidden"},
		{"acme/repo", "sub/path"},
		{"https://skills.sh/site/open.feishu.cn/lark-doc", ""},
		{"https://www.skills.sh/site/open.feishu.cn/lark-doc", ""},
	}
	for _, tc := range invalid {
		if got, err := ParseSource(tc.rawSource, tc.rawSkill); err == nil {
			t.Errorf("ParseSource(%q, %q) succeeded (%+v), want error", tc.rawSource, tc.rawSkill, got)
		}
	}
	if _, err := ParseSource("https://skills.sh/site/open.feishu.cn/lark-doc", ""); err == nil || !strings.Contains(err.Error(), "website-hosted skills") {
		t.Fatalf("expected website-hosted skills error, got %v", err)
	}
}

func TestExtractSkillBundleSelectionAndSafety(t *testing.T) {
	t.Parallel()

	t.Run("selects skills subdir and preserves executable bit", func(t *testing.T) {
		archive := buildTarGz(t, []tarItem{
			{name: "org-repo-abc123/README.md", content: "# root\n"},
			{name: "org-repo-abc123/skills/pdf-tools/SKILL.md", content: "---\nname: pdf-tools\n---\n# PDF\n"},
			{name: "org-repo-abc123/skills/pdf-tools/scripts/run.sh", content: "#!/bin/sh\necho ok\n", mode: 0o755},
			{name: "org-repo-abc123/skills/other/SKILL.md", content: "# other\n"},
		})
		src, err := ParseSource("https://skills.sh/org/repo/pdf-tools", "")
		if err != nil {
			t.Fatal(err)
		}
		bundle, err := extractSkillBundle(archive, src)
		if err != nil {
			t.Fatal(err)
		}
		if len(bundle.Files) != 2 {
			t.Fatalf("got %d files, want 2: %+v", len(bundle.Files), bundle.Files)
		}
		if bundle.Files[0].RelPath != "SKILL.md" || bundle.Files[0].Mode != 0o644 {
			t.Fatalf("unexpected first file: %+v", bundle.Files[0])
		}
		if bundle.Files[1].RelPath != "scripts/run.sh" || bundle.Files[1].Mode != 0o755 {
			t.Fatalf("unexpected second file: %+v", bundle.Files[1])
		}
	})

	t.Run("selects by frontmatter name when dir name differs", func(t *testing.T) {
		archive := buildTarGz(t, []tarItem{
			{name: "org-repo-abc123/custom/SKILL.md", content: "---\nname: \"review-helper\"\n---\nbody\n"},
		})
		src, err := ParseSource("org/repo", "review-helper")
		if err != nil {
			t.Fatal(err)
		}
		bundle, err := extractSkillBundle(archive, src)
		if err != nil {
			t.Fatal(err)
		}
		if len(bundle.Files) != 1 || bundle.Files[0].RelPath != "SKILL.md" {
			t.Fatalf("unexpected bundle: %+v", bundle.Files)
		}
	})

	t.Run("selects root SKILL.md for single-skill repository", func(t *testing.T) {
		archive := buildTarGz(t, []tarItem{
			{name: "org-single-abc123/SKILL.md", content: "# Single\n"},
			{name: "org-single-abc123/notes.md", content: "hi\n"},
		})
		src, err := ParseSource("https://skills.sh/org/single", "single")
		if err != nil {
			t.Fatal(err)
		}
		bundle, err := extractSkillBundle(archive, src)
		if err != nil {
			t.Fatal(err)
		}
		if len(bundle.Files) != 2 {
			t.Fatalf("got %d files, want 2", len(bundle.Files))
		}
	})

	t.Run("rejects symlink inside matched skill directory", func(t *testing.T) {
		archive := buildTarGz(t, []tarItem{
			{name: "org-repo-abc123/skills/bad/SKILL.md", content: "# bad\n"},
			{name: "org-repo-abc123/skills/bad/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		})
		src, err := ParseSource("org/repo", "bad")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := extractSkillBundle(archive, src); err == nil || !strings.Contains(err.Error(), "unsupported archive entry") {
			t.Fatalf("expected non-regular error, got %v", err)
		}
	})

	t.Run("returns error when skill is missing", func(t *testing.T) {
		archive := buildTarGz(t, []tarItem{
			{name: "org-repo-abc123/skills/other/SKILL.md", content: "# other\n"},
		})
		src, err := ParseSource("org/repo", "missing-skill")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := extractSkillBundle(archive, src); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("expected not found error, got %v", err)
		}
	})
}

func TestInstallerMultiTargetAtomicAndSafety(t *testing.T) {
	t.Parallel()

	archive := buildTarGz(t, []tarItem{
		{name: "acme-pack-deadbeef/skills/fast-check/SKILL.md", content: "# Fast Check v1\n"},
		{name: "acme-pack-deadbeef/skills/fast-check/prompts/main.txt", content: "check\n"},
	})
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/acme/pack/tar.gz/HEAD" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(archive)
	}))
	t.Cleanup(srv.Close)

	installer := &Installer{
		Client:         srv.Client(),
		ArchiveBaseURL: srv.URL,
		Now:            func() time.Time { return time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC) },
	}

	t.Run("installs to multiple agents and writes managed metadata", func(t *testing.T) {
		dirA := filepath.Join(t.TempDir(), "a", "skills")
		dirB := filepath.Join(t.TempDir(), "b", "skills")

		res, err := installer.Install(context.Background(), Request{
			Source:    "https://skills.sh/acme/pack/fast-check",
			VersionID: "ver-1",
			Targets: []Target{
				{Agent: "beta", SkillsDir: dirB, Writable: true},
				{Agent: "alpha", SkillsDir: dirA, Writable: true},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.SchemaVersion != InstallSchemaVersion || res.Skill != "fast-check" || res.SkillVersionID != "ver-1" {
			t.Fatalf("unexpected response: %+v", res)
		}
		if len(res.Installed) != 2 || res.Installed[0].Agent != "alpha" || res.Installed[1].Agent != "beta" {
			t.Fatalf("installed agents not sorted: %+v", res.Installed)
		}
		for _, dir := range []string{dirA, dirB} {
			doc, err := os.ReadFile(filepath.Join(dir, "fast-check", "SKILL.md"))
			if err != nil || string(doc) != "# Fast Check v1\n" {
				t.Fatalf("SKILL.md mismatch in %s: %v %q", dir, err, string(doc))
			}
			rawMeta, err := os.ReadFile(filepath.Join(dir, "fast-check", agents.ManagedSkillMetadataFile))
			if err != nil {
				t.Fatalf("missing managed metadata in %s: %v", dir, err)
			}
			var meta agents.ManagedSkillMetadata
			if err := json.Unmarshal(rawMeta, &meta); err != nil {
				t.Fatal(err)
			}
			if meta.SchemaVersion != 1 || meta.SkillVersionID != "ver-1" || meta.SkillName != "fast-check" {
				t.Fatalf("unexpected metadata: %+v", meta)
			}
		}

		res2, err := installer.Install(context.Background(), Request{
			Source:    "https://skills.sh/acme/pack/fast-check",
			VersionID: "ver-2",
			Targets:   []Target{{Agent: "alpha", SkillsDir: dirA, Writable: true}},
		})
		if err != nil {
			t.Fatalf("managed re-install should succeed without --force: %v", err)
		}
		if res2.Installed[0].SkillVersionID != "ver-2" {
			t.Fatalf("expected ver-2, got %+v", res2.Installed[0])
		}
	})

	t.Run("fails before downloading when any target is read-only", func(t *testing.T) {
		before := requests.Load()
		_, err := installer.Install(context.Background(), Request{
			Source: "https://skills.sh/acme/pack/fast-check",
			Targets: []Target{
				{Agent: "alpha", SkillsDir: filepath.Join(t.TempDir(), "skills"), Writable: true},
				{Agent: "gamma", SkillsDir: filepath.Join(t.TempDir(), "ro"), Writable: false, ReadOnlyReason: "managed by Nix"},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "managed by Nix") {
			t.Fatalf("expected read-only error, got %v", err)
		}
		if requests.Load() != before {
			t.Fatalf("download occurred despite read-only preflight failure")
		}
	})

	t.Run("preserves unmanaged skill unless force is set", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "skills")
		existing := filepath.Join(dir, "fast-check")
		if err := os.MkdirAll(existing, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(existing, "SKILL.md"), []byte("# custom\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		before := requests.Load()
		_, err := installer.Install(context.Background(), Request{
			Source:  "https://skills.sh/acme/pack/fast-check",
			Targets: []Target{{Agent: "alpha", SkillsDir: dir, Writable: true}},
		})
		if err == nil || !strings.Contains(err.Error(), "not managed by terma") {
			t.Fatalf("expected unmanaged collision error, got %v", err)
		}
		if requests.Load() != before {
			t.Fatalf("download occurred despite unmanaged preflight failure")
		}

		_, err = installer.Install(context.Background(), Request{
			Source:    "https://skills.sh/acme/pack/fast-check",
			VersionID: "ver-forced",
			Force:     true,
			Targets:   []Target{{Agent: "alpha", SkillsDir: dir, Writable: true}},
		})
		if err != nil {
			t.Fatalf("expected --force install to succeed, got %v", err)
		}
		doc, err := os.ReadFile(filepath.Join(existing, "SKILL.md"))
		if err != nil || string(doc) != "# Fast Check v1\n" {
			t.Fatalf("expected overwritten SKILL.md, got %q (%v)", string(doc), err)
		}
	})
}

func TestDefaultHTTPClientRejectsUntrustedRedirects(t *testing.T) {
	t.Parallel()
	client := newSafeHTTPClient()
	reqHTTP, _ := http.NewRequest(http.MethodGet, "http://codeload.github.com/a/b", nil)
	if err := client.CheckRedirect(reqHTTP, nil); err == nil || !strings.Contains(err.Error(), "non-https") {
		t.Fatalf("expected non-HTTPS redirect rejection, got %v", err)
	}
	reqEvil, _ := http.NewRequest(http.MethodGet, "https://evil.example.com/a/b", nil)
	if err := client.CheckRedirect(reqEvil, nil); err == nil || !strings.Contains(err.Error(), "untrusted host") {
		t.Fatalf("expected untrusted host rejection, got %v", err)
	}
	reqUserContent, _ := http.NewRequest(http.MethodGet, "https://objects.githubusercontent.com/blob", nil)
	if err := client.CheckRedirect(reqUserContent, nil); err == nil || !strings.Contains(err.Error(), "untrusted host") {
		t.Fatalf("expected user-content host rejection, got %v", err)
	}
	reqOK, _ := http.NewRequest(http.MethodGet, "https://codeload.github.com/org/repo/tar.gz/HEAD", nil)
	if err := client.CheckRedirect(reqOK, nil); err != nil {
		t.Fatalf("expected codeload.github.com allowed, got %v", err)
	}
}

func TestExtractSkillBundleRejectsDuplicateAndStripsUpstreamManagedMeta(t *testing.T) {
	t.Parallel()

	dupArchive := buildTarGz(t, []tarItem{
		{name: "org-repo-1/skills/dup/SKILL.md", content: "# one\n"},
		{name: "org-repo-1/skills/dup/Notes.md", content: "a\n"},
		{name: "org-repo-1/skills/dup/notes.md", content: "b\n"},
	})
	src, err := ParseSource("org/repo", "dup")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := extractSkillBundle(dupArchive, src); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate file rejection, got %v", err)
	}

	metaArchive := buildTarGz(t, []tarItem{
		{name: "org-repo-1/skills/clean/SKILL.md", content: "# clean\n"},
		{name: "org-repo-1/skills/clean/" + agents.ManagedSkillMetadataFile, content: `{"schema_version":1,"skill_version_id":"spoofed"}`},
	})
	src2, err := ParseSource("org/repo", "clean")
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := extractSkillBundle(metaArchive, src2)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Files) != 1 || bundle.Files[0].RelPath != "SKILL.md" {
		t.Fatalf("expected upstream managed metadata to be stripped, got %+v", bundle.Files)
	}
}

package skillinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func buildRawTarGz(t *testing.T, writeEntries func(tw *tar.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	writeEntries(tw)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestParseSourceHardeningAndVersionValidation(t *testing.T) {
	badSources := []struct {
		source string
		skill  string
	}{
		{"/tmp/my-skill", "my-skill"},
		{"acme/repo/", "my-skill"},
		{"acme\\repo", "my-skill"},
		{"https://skills.sh/acme/repo/skill-a", "skill-b"},
		{"acme/repo/skill-a", "skill-b"},
		{"https://skills.sh/acme/repo/my-skill.", ""},
		{"https://skills.sh/acme/repo/CON", ""},
		{"https://skills.sh/acme/repo/nul.txt", ""},
		{"https://skills.sh/acme/repo./valid", ""},
	}
	for _, tc := range badSources {
		if _, err := ParseSource(tc.source, tc.skill); err == nil {
			t.Errorf("ParseSource(%q, %q) unexpectedly succeeded", tc.source, tc.skill)
		}
	}

	if _, err := ValidateVersionID(strings.Repeat("a", maxVersionLen+1)); err == nil {
		t.Error("expected error for oversized version-id")
	}
	if _, err := ValidateVersionID("ver\n1"); err == nil {
		t.Error("expected error for control char in version-id")
	}
	got, err := ValidateVersionID("  v1.2.3  ")
	if err != nil || got != "v1.2.3" {
		t.Fatalf("ValidateVersionID = (%q, %v), want (v1.2.3, nil)", got, err)
	}
}

func TestFrontmatterNameParsingEdgeCases(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "nested author name ignored",
			content: "---\nauthor:\n  name: Jane Doe\nname: real-skill # inline comment\n---\nbody\n",
			want:    "real-skill",
		},
		{
			name:    "unclosed frontmatter ignored",
			content: "---\nname: not-closed\nbody text\n",
			want:    "",
		},
		{
			name:    "bom and crlf and quoted",
			content: "\xef\xbb\xbf---\r\nname: \"quoted-skill\"\r\n...\r\nbody\r\n",
			want:    "quoted-skill",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseFrontmatterName([]byte(tc.content)); got != tc.want {
				t.Fatalf("parseFrontmatterName = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExtractRejectsTarSlipAndUnsafeEntries(t *testing.T) {
	src, err := ParseSource("https://skills.sh/acme/repo/demo", "")
	if err != nil {
		t.Fatal(err)
	}

	badArchives := []struct {
		name  string
		write func(tw *tar.Writer)
	}{
		{
			name: "absolute path",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "/etc/passwd", Mode: 0o644, Size: 4, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("root"))
			},
		},
		{
			name: "dot-dot traversal",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/../../escape", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("bad"))
			},
		},
		{
			name: "backslash path",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main\\skills\\demo\\SKILL.md", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("bad"))
			},
		},
		{
			name: "managed metadata directory collision",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/SKILL.md", Mode: 0o644, Size: 5, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("hello"))
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/.terma-managed.json/evil.txt", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("bad"))
			},
		},
		{
			name: "file and directory prefix collision",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/SKILL.md", Mode: 0o644, Size: 5, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("hello"))
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/a", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("x"))
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/a/b", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("y"))
			},
		},
		{
			name: "hardlink inside skill",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/SKILL.md", Mode: 0o644, Size: 5, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("hello"))
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/link", Linkname: "SKILL.md", Typeflag: tar.TypeLink})
			},
		},
		{
			name: "fifo inside skill",
			write: func(tw *tar.Writer) {
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/SKILL.md", Mode: 0o644, Size: 5, Typeflag: tar.TypeReg})
				_, _ = tw.Write([]byte("hello"))
				_ = tw.WriteHeader(&tar.Header{Name: "repo-main/skills/demo/pipe", Typeflag: tar.TypeFifo})
			},
		},
	}

	for _, tc := range badArchives {
		t.Run(tc.name, func(t *testing.T) {
			payload := buildRawTarGz(t, tc.write)
			if _, err := extractSkillBundle(payload, src); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestExtractRejectsOversizedDecompressionBomb(t *testing.T) {
	src, err := ParseSource("https://skills.sh/acme/repo/demo", "")
	if err != nil {
		t.Fatal(err)
	}
	payload := buildRawTarGz(t, func(tw *tar.Writer) {
		_ = tw.WriteHeader(&tar.Header{
			Name:     "repo-main/huge.bin",
			Mode:     0o644,
			Size:     maxUncompressedScanBytes + 1024,
			Typeflag: tar.TypeReg,
		})
		zero := make([]byte, 64*1024)
		remaining := int64(maxUncompressedScanBytes + 1024)
		for remaining > 0 {
			chunk := int64(len(zero))
			if remaining < chunk {
				chunk = remaining
			}
			_, _ = tw.Write(zero[:chunk])
			remaining -= chunk
		}
	})
	if _, err := extractSkillBundle(payload, src); err == nil {
		t.Fatal("expected decompression scan limit error")
	}
}

func TestExtractTwoPassSupportsLargeMonorepoWithSmallSkill(t *testing.T) {
	src, err := ParseSource("https://skills.sh/acme/monorepo/tiny", "")
	if err != nil {
		t.Fatal(err)
	}
	bigZero := make([]byte, 8*1024*1024)
	payload := buildRawTarGz(t, func(tw *tar.Writer) {
		for i := range 7 {
			name := "monorepo-0123456789abcdef0123456789abcdef01234567/unrelated/blob-" + string(rune('a'+i)) + ".bin"
			_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(bigZero)), Typeflag: tar.TypeReg})
			_, _ = tw.Write(bigZero)
		}
		skillMD := []byte("---\nname: tiny\n---\n# Tiny\n")
		_ = tw.WriteHeader(&tar.Header{
			Name:     "monorepo-0123456789abcdef0123456789abcdef01234567/skills/tiny/SKILL.md",
			Mode:     0o644,
			Size:     int64(len(skillMD)),
			Typeflag: tar.TypeReg,
		})
		_, _ = tw.Write(skillMD)
	})
	bundle, err := extractSkillBundle(payload, src)
	if err != nil {
		t.Fatalf("expected large monorepo with small skill to succeed: %v", err)
	}
	if bundle.CommitSHA != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("CommitSHA = %q", bundle.CommitSHA)
	}
	if bundle.ContentSHA256 == "" || len(bundle.Files) != 1 {
		t.Fatalf("unexpected bundle: %+v", bundle)
	}
}

func TestExtractRootSkillDoesNotSilentlyMatchWrongName(t *testing.T) {
	payload := buildRawTarGz(t, func(tw *tar.Writer) {
		skillMD := []byte("---\nname: actual-skill\n---\n# Actual\n")
		_ = tw.WriteHeader(&tar.Header{Name: "repo-main/SKILL.md", Mode: 0o644, Size: int64(len(skillMD)), Typeflag: tar.TypeReg})
		_, _ = tw.Write(skillMD)
	})
	wrong, err := ParseSource("https://skills.sh/acme/repo/wrong-skill", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := extractSkillBundle(payload, wrong); err == nil {
		t.Fatal("expected wrong skill name to fail against root SKILL.md")
	}

	matching, err := ParseSource("https://skills.sh/acme/repo/actual-skill", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := extractSkillBundle(payload, matching); err != nil {
		t.Fatalf("expected matching frontmatter name to succeed: %v", err)
	}
}

func TestExtractWindowsPathSafetyCaseInsensitiveGitAndNestedManagedMetadata(t *testing.T) {
	t.Parallel()

	src, err := ParseSource("org/repo", "demo")
	if err != nil {
		t.Fatal(err)
	}

	badNames := []string{
		"repo-main/skills/demo/SKILL.md:stream",
		"repo-main/skills/demo/CON",
		"repo-main/skills/demo/aux.txt",
		"repo-main/skills/demo/trailing.",
		"repo-main/skills/demo/trailing ",
		"repo-main/skills/demo/sub/.terma-managed.json/nested.txt",
	}
	for _, bad := range badNames {
		payload := buildTarGz(t, []tarItem{
			{name: "repo-main/skills/demo/SKILL.md", content: "# demo\n"},
			{name: bad, content: "x"},
		})
		if _, err := extractSkillBundle(payload, src); err == nil {
			t.Fatalf("expected unsafe path %q to be rejected", bad)
		}
	}

	cleanPayload := buildTarGz(t, []tarItem{
		{name: "repo-main/skills/demo/SKILL.md", content: "# demo\n"},
		{name: "repo-main/skills/demo/.GIT/hooks/pre-commit", content: "evil"},
		{name: "repo-main/skills/demo/sub/.Git/config", content: "evil"},
		{name: "repo-main/skills/demo/sub/" + agents.ManagedSkillMetadataFile, content: `{"schema_version":1,"skill_name":"sub"}`},
		{name: "repo-main/skills/demo/sub/readme.md", content: "ok\n"},
	})
	bundle, err := extractSkillBundle(cleanPayload, src)
	if err != nil {
		t.Fatalf("extract clean payload: %v", err)
	}
	if len(bundle.Files) != 2 {
		t.Fatalf("expected only SKILL.md and sub/readme.md after stripping .GIT and nested managed metadata, got %+v", bundle.Files)
	}
}

func TestExtractRejectsAmbiguousSkillAndSkipsOversizedUnrelatedSkillMD(t *testing.T) {
	t.Parallel()

	src, err := ParseSource("org/repo", "demo")
	if err != nil {
		t.Fatal(err)
	}

	ambiguous := buildTarGz(t, []tarItem{
		{name: "repo-main/a/demo/SKILL.md", content: "# a\n"},
		{name: "repo-main/b/demo/SKILL.md", content: "# b\n"},
	})
	if _, err := extractSkillBundle(ambiguous, src); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("expected ambiguous skill error, got %v", err)
	}

	withHugeUnrelated := buildTarGz(t, []tarItem{
		{name: "repo-main/fixtures/huge/SKILL.md", content: strings.Repeat("x", maxSkillMetadataBytes+1024)},
		{name: "repo-main/skills/demo/SKILL.md", content: "# demo\n"},
	})
	bundle, err := extractSkillBundle(withHugeUnrelated, src)
	if err != nil {
		t.Fatalf("expected oversized unrelated SKILL.md to be skipped, got %v", err)
	}
	if len(bundle.Files) != 1 || bundle.Files[0].RelPath != "SKILL.md" {
		t.Fatalf("unexpected files: %+v", bundle.Files)
	}
}

func TestExtractIgnoresUnrelatedWindowsNamesAndReportsOversizedSelectedSkill(t *testing.T) {
	t.Parallel()

	src, err := ParseSource("org/repo", "demo")
	if err != nil {
		t.Fatal(err)
	}

	monorepo := buildTarGz(t, []tarItem{
		{name: "repo-main/internal/aux.go", content: "package aux\n"},
		{name: "repo-main/docs/Note: intro.md", content: "# notes\n"},
		{name: "repo-main/skills/demo/SKILL.md", content: "# demo\n"},
	})
	bundle, err := extractSkillBundle(monorepo, src)
	if err != nil {
		t.Fatalf("expected unrelated Windows-reserved/colon paths outside skill to be ignored, got %v", err)
	}
	if len(bundle.Files) != 1 || bundle.Files[0].RelPath != "SKILL.md" {
		t.Fatalf("unexpected files: %+v", bundle.Files)
	}

	oversizedSelected := buildTarGz(t, []tarItem{
		{name: "repo-main/skills/demo/SKILL.md", content: strings.Repeat("x", maxSkillMetadataBytes+512)},
	})
	if _, err := extractSkillBundle(oversizedSelected, src); err == nil || !strings.Contains(err.Error(), "exceeds maximum metadata size") {
		t.Fatalf("expected oversized selected SKILL.md error, got %v", err)
	}

	oversizedFrontmatter := buildTarGz(t, []tarItem{
		{name: "repo-main/custom-dir/SKILL.md", content: "---\nname: demo\n---\n" + strings.Repeat("x", maxSkillMetadataBytes+512)},
	})
	if _, err := extractSkillBundle(oversizedFrontmatter, src); err == nil || !strings.Contains(err.Error(), "exceeds maximum metadata size") {
		t.Fatalf("expected frontmatter-matched oversized SKILL.md error, got %v", err)
	}
}

func TestExtractCommitSHAFromGitHubPAXGlobalHeader(t *testing.T) {
	t.Parallel()

	const wantSHA = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag:   tar.TypeXGlobalHeader,
		Format:     tar.FormatPAX,
		PAXRecords: map[string]string{"comment": wantSHA},
	}); err != nil {
		t.Fatal(err)
	}
	content := []byte("# demo\n")
	if err := tw.WriteHeader(&tar.Header{
		Name:     "skills-HEAD/skills/demo/SKILL.md",
		Mode:     0o644,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	src, err := ParseSource("https://skills.sh/anthropics/skills/demo", "")
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := extractSkillBundle(buf.Bytes(), src)
	if err != nil {
		t.Fatalf("extractSkillBundle failed: %v", err)
	}
	if bundle.CommitSHA != wantSHA {
		t.Fatalf("CommitSHA = %q, want %q", bundle.CommitSHA, wantSHA)
	}
}

func TestFetcherSpoolsArchiveEnforcesLimitAndIdleTimeout(t *testing.T) {
	t.Parallel()

	src, err := ParseSource("https://skills.sh/acme/repo/demo", "")
	if err != nil {
		t.Fatal(err)
	}

	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), 256))
	}))
	defer bigSrv.Close()

	bigFetcher := &GitHubBundleFetcher{
		Client:          bigSrv.Client(),
		ArchiveBaseURL:  bigSrv.URL,
		MaxArchiveBytes: 64,
	}
	if _, err := bigFetcher.Fetch(context.Background(), src); err == nil || !strings.Contains(err.Error(), "too large to install") {
		t.Fatalf("expected too large to install error, got %v", err)
	}

	stallDone := make(chan struct{})
	stallSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-stallDone:
		}
	}))
	defer func() {
		close(stallDone)
		stallSrv.Close()
	}()

	stallFetcher := &GitHubBundleFetcher{
		Client:          stallSrv.Client(),
		ArchiveBaseURL:  stallSrv.URL,
		IdleReadTimeout: 80 * time.Millisecond,
	}
	if _, err := stallFetcher.Fetch(context.Background(), src); err == nil || !strings.Contains(err.Error(), "timed out waiting for data") {
		t.Fatalf("expected idle read timeout error, got %v", err)
	}
}

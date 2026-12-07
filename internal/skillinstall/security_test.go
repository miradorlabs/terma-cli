package skillinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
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

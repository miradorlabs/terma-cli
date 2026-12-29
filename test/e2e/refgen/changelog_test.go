package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

const (
	dshIntro = "[中文](#cn-v0.4.0-rc.1) | [English](#en-v0.4.0-rc.1)\n\n" +
		"<h3 id=\"cn-v0.4.0-rc.1\">新增功能</h3>\n\n- 新增会话全文搜索 SessionSearch。 @Magolor\n\n"
	dshEnglish  = "<h3 id=\"en-v0.4.0-rc.1\">New Features</h3>" + dshItems
	dshMarkdown = "### New Features" + dshItems
	dshItems    = "\n\n- Add session full-text search. by @Magolor\n\n" +
		"### Bug Fixes\n\n- Fix scrolling.\n\nFull Changelog: https://example.org/compare"
)

func TestDeepSeekReleaseNotes(t *testing.T) {
	old := fetcher
	t.Cleanup(func() { fetcher = old })
	legacy := "## English\r\n\r\n### New Features\r\n\r\n- Search"
	community := "[中文](#cn-v1-community) | [English](#en-v1-community)\r\n\r\n- 搜索\r\n\r\n" +
		"<h3 id=\"en-v1-community\">Improvements</h3>\r\n\r\n- Search"
	mismatch := dshIntro + "<h3 id=\"en-v0.3.0-rc.5\">Improvements</h3>\n- Bug fixes"
	empty := dshIntro + "<h3 id=\"en-v0.4.0-rc.1\">New Features</h3>"
	for _, tc := range []struct{ harness, body, want string }{
		{"dsh", dshIntro + dshEnglish, dshMarkdown},
		{"dsh", dshIntro + strings.Repeat("- 中文\n", refdiff.MaxChangelogText/4) + dshEnglish, dshMarkdown},
		{"dsh", "[中文](#中文) | [English](#english)\r\n\r\n## 中文\r\n\r\n- 搜索\r\n\r\n" + legacy, legacy},
		{"dsh", community, "### Improvements\r\n\r\n- Search"},
		{"dsh", "[中文](#chinese) | [English](#english)\n- 搜索\n<h2 id=\"english\">English</h2>\n- Search", "## English\n- Search"},
		{"dsh", dshMarkdown, dshMarkdown},
		{"dsh", mismatch, mismatch},
		{"dsh", empty, empty},
		{"dsh", dshIntro + "- 更多", dshIntro + "- 更多"},
		{"codex", dshIntro + dshEnglish, dshIntro + dshEnglish},
	} {
		fetcher = func(string) ([]byte, error) {
			return json.Marshal(map[string]string{"body": tc.body, "html_url": "https://example.org/release"})
		}
		var notes changelogs
		got := notes.of(tc.harness, "0.4.0-rc.1")
		if got == nil || got.URL != "https://example.org/release" || got.Text != tc.want || got.Truncated {
			t.Errorf("%s: expected %q, got %.300v", tc.harness, tc.want, got)
		}
	}
}

func TestRepublishDeepSeekReleaseNotes(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	for _, v := range []string{"0.3.0-rc.5", "0.4.0-rc.1"} {
		if err := writeJSON(filepath.Join(dir, "dsh", "versions", v+".json"), Snapshot{Harness: "dsh", Version: v, CapturedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	note := ChangelogNote{URL: "https://example.org/release", Text: dshIntro + dshEnglish, Truncated: true}
	diffPath := filepath.Join(dir, "dsh", "diffs", "0.3.0-rc.5..0.4.0-rc.1.json")
	d := Diff{Harness: "dsh", From: "0.3.0-rc.5", To: "0.4.0-rc.1", GeneratedAt: at, Changelog: &note,
		Changes: []Change{{Category: "tools", Path: []string{"tools", "SessionSearch"}, Documented: new(true)}}}
	if err := writeJSON(diffPath, d); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "dsh", "changelog.json")
	if err := writeJSON(logPath, Changelogs{Harness: "dsh", Versions: map[string]ChangelogNote{d.From: note}}); err != nil {
		t.Fatal(err)
	}
	if _, err := publish(dir, night{now: at.Add(time.Hour)}, options{}); err != nil {
		t.Fatal(err)
	}
	var log Changelogs
	var got Diff
	if err := readJSON(logPath, &log); err != nil {
		t.Fatal(err)
	}
	if err := readJSON(diffPath, &got); err != nil {
		t.Fatal(err)
	}
	note.Text = dshMarkdown
	if got.Changelog == nil || *got.Changelog != note || log.Versions[d.From] != note || log.Versions[d.To] != note {
		t.Fatalf("republished notes: %+v, %+v", got.Changelog, log.Versions)
	}
	if !got.GeneratedAt.Equal(at) || len(got.Changes) != 1 || got.Changes[0].Documented == nil || *got.Changes[0].Documented ||
		got.Summary.Undocumented == nil || *got.Summary.Undocumented != 1 {
		t.Fatalf("expected the same diff with updated documentation flags: %+v", got)
	}
}

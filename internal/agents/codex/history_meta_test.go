package codex

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestMalformedSessionMetaCannotLoseGitEvidence(t *testing.T) {
	for _, meta := range []string{`{"git":{"repository_url":123}}`, `{"cli_version":1,"git":{"repository_url":"https://github.com/org/repo"}}`, `null`} {
		for _, scan := range []bool{false, true} {
			p := newCodexHistoryParser("s", false, scan, func(agents.HistorySegment) error { return nil })
			if err := p.handleLine([]byte(`{"type":"session_meta","payload":`+meta+"}"), 0); err == nil {
				t.Errorf("scan=%t accepted malformed metadata %s", scan, meta)
			}
		}
	}
}
func TestLargeSessionMetaKeepsParent(t *testing.T) {
	meta := strings.Replace(codexMetaLine("child", "parent"), "work/a", strings.Repeat("x", 1<<20), 1)
	path := writeCodexRollout(t, t.TempDir(), "rollout-child.jsonl", meta, 0600)
	id, parent, failed := peekCodexRolloutMeta(path)
	if failed || id != "child" || parent != "parent" {
		t.Fatalf("id=%s parent=%s failed=%v", id, parent, failed)
	}
}

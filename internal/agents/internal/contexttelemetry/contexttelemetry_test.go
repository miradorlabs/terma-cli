package contexttelemetry

import (
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestByteTrackerIsolatesAgentsAndResetsOnCompaction(t *testing.T) {
	t.Parallel()
	var tr ByteTracker
	tr.SetSystem("", 1000)
	tr.AddMessages("", 500)
	tr.AddToolResult("", "Read", 2400)
	tr.AddToolResult("", "Bash", 300)
	tr.AddMessages("sub-1", 250)
	tr.AddToolResult("sub-1", "view_file", 800)

	mainSnap := tr.Snapshot("")
	if mainSnap.SystemBytes != 1000 || mainSnap.MessagesBytes != 500 || mainSnap.FilesBytes != 2400 || mainSnap.ToolsBytes != 300 || mainSnap.SummaryBytes != 0 {
		t.Fatalf("unexpected main snapshot: %+v", mainSnap)
	}
	subSnap := tr.Snapshot("sub-1")
	if subSnap.SystemBytes != 0 || subSnap.MessagesBytes != 250 || subSnap.FilesBytes != 800 || subSnap.ToolsBytes != 0 {
		t.Fatalf("unexpected subagent snapshot: %+v", subSnap)
	}

	tr.Compact("", 640)
	afterCompact := tr.Snapshot("")
	if afterCompact.SystemBytes != 0 || afterCompact.MessagesBytes != 0 || afterCompact.FilesBytes != 0 || afterCompact.ToolsBytes != 0 || afterCompact.SummaryBytes != 640 {
		t.Fatalf("expected main reset with summary bytes, got %+v", afterCompact)
	}
	if got := tr.Snapshot("sub-1"); got != subSnap {
		t.Fatalf("compacting main mutated subagent: %+v != %+v", got, subSnap)
	}

	attrs := afterCompact.AppendOTLP(nil)
	if len(attrs) != 5 {
		t.Fatalf("expected 5 breakdown attrs, got %+v", attrs)
	}
	gotAttrs := map[string]int64{}
	for _, kv := range attrs {
		gotAttrs[kv.Key] = kv.Value.GetIntValue()
	}
	if gotAttrs[semconv.TermaContextBreakdownSummaryBytesKey] != 640 ||
		gotAttrs[semconv.TermaContextBreakdownSystemBytesKey] != 0 ||
		gotAttrs[semconv.TermaContextBreakdownToolsBytesKey] != 0 ||
		gotAttrs[semconv.TermaContextBreakdownFilesBytesKey] != 0 ||
		gotAttrs[semconv.TermaContextBreakdownMessagesBytesKey] != 0 {
		t.Fatalf("unexpected breakdown attrs: %+v", gotAttrs)
	}
	if empty := (CategoryBytes{}).AppendOTLP(nil); len(empty) != 0 {
		t.Fatalf("expected empty CategoryBytes to emit no attrs, got %+v", empty)
	}
}

func TestExtractPromptSkills(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "claude skill format",
			text: "<command-name>pdf</command-name>\n<skill-format>true</skill-format>\nBase directory for this skill: /Users/dev/.claude/skills/pdf",
			want: []string{"pdf"},
		},
		{
			name: "codex xml skills",
			text: "<skills_instructions>\n<skill>\n<name>git-review</name>\n<description>Review PRs</description>\n</skill>\n<skill><name>go-test</name></skill>\n</skills_instructions>",
			want: []string{"git-review", "go-test"},
		},
		{
			name: "pi slash skill and uri",
			text: "/skill:refactor-go please follow skill://code-style",
			want: []string{"refactor-go", "code-style"},
		},
		{
			name: "command name without skill format ignored",
			text: "<command-name>/login</command-name>",
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractPromptSkills(tc.text)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ExtractPromptSkills = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExtractToolSkill(t *testing.T) {
	t.Parallel()
	if name, ok := ExtractToolSkill("Skill", `{"skill":"deploy-prod","args":"--dry-run"}`); !ok || name != "deploy-prod" {
		t.Fatalf("Claude Skill tool = (%q, %v), want (deploy-prod, true)", name, ok)
	}
	if name, ok := ExtractToolSkill("read_skill", map[string]any{"name": "architecture"}); !ok || name != "architecture" {
		t.Fatalf("Muse read_skill = (%q, %v), want (architecture, true)", name, ok)
	}
	if name, ok := ExtractToolSkill("view_file", map[string]any{"AbsolutePath": "/Users/dev/.agents/skills/rust-perf/SKILL.md"}); !ok || name != "rust-perf" {
		t.Fatalf("SKILL.md read = (%q, %v), want (rust-perf, true)", name, ok)
	}
	if name, ok := ExtractToolSkill("Read", map[string]any{"file_path": "/repo/README.md"}); ok || name != "" {
		t.Fatalf("regular file read = (%q, %v), want empty", name, ok)
	}
}

func TestClaudeContextWindowAndNormalizeTrigger(t *testing.T) {
	t.Parallel()
	if got := ClaudeContextWindow("claude-opus-4-6[1m]"); got != 1_000_000 {
		t.Fatalf("1m window = %d, want 1000000", got)
	}
	if got := ClaudeContextWindow("claude-sonnet-4-5-20250929"); got != 200_000 {
		t.Fatalf("200k window = %d, want 200000", got)
	}
	if got := ClaudeContextWindow("unknown-model"); got != 0 {
		t.Fatalf("unknown window = %d, want 0", got)
	}
	trTrue := true
	trFalse := false
	if got := NormalizeCompactionTrigger("threshold", nil); got != semconv.TermaCompactionTriggerAuto {
		t.Fatalf("threshold trigger = %q, want auto", got)
	}
	if got := NormalizeCompactionTrigger("", &trTrue); got != semconv.TermaCompactionTriggerAuto {
		t.Fatalf("auto=true trigger = %q, want auto", got)
	}
	if got := NormalizeCompactionTrigger("", &trFalse); got != semconv.TermaCompactionTriggerManual {
		t.Fatalf("auto=false trigger = %q, want manual", got)
	}
	if got := NormalizeCompactionTrigger("", nil); got != "" {
		t.Fatalf("unknown trigger = %q, want empty", got)
	}
}

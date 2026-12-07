package contexttelemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	if afterCompact.SystemBytes != 1000 || afterCompact.MessagesBytes != 0 || afterCompact.FilesBytes != 0 || afterCompact.ToolsBytes != 0 || afterCompact.SummaryBytes != 640 {
		t.Fatalf("expected main reset preserving system bytes with summary bytes, got %+v", afterCompact)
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
		gotAttrs[semconv.TermaContextBreakdownSystemBytesKey] != 1000 ||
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
			text: "/skill:refactor-go\nskill://code-style/SKILL.md",
			want: []string{"refactor-go", "code-style"},
		},
		{
			name: "inline prose mentions ignored",
			text: "Please check skill://code-style and <skill name=\"fake\">body</skill> or <skill><name>fake2</name></skill> in docs",
			want: nil,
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
	if got := ClaudeContextWindow("claude-sonnet-4-6[200k]"); got != 200_000 {
		t.Fatalf("200k window = %d, want 200000", got)
	}
	if got := ClaudeContextWindow("claude-sonnet-4-5-20250929"); got != 0 {
		t.Fatalf("bare claude model window = %d, want 0 (omitted when not explicit)", got)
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

func TestByteTrackerCapsSubagentsPreservingMain(t *testing.T) {
	t.Parallel()
	var tr ByteTracker
	tr.SetSystem("", 500)
	tr.AddMessages("", 120)
	for i := range maxTrackedAgents + 50 {
		tr.AddMessages("sub-"+string(rune('A'+i/26))+string(rune('a'+i%26))+string(rune('0'+i%10)), 10)
	}
	if len(tr.byAgent) > maxTrackedAgents {
		t.Fatalf("byAgent len = %d, want <= %d", len(tr.byAgent), maxTrackedAgents)
	}
	mainSnap := tr.Snapshot("")
	if mainSnap.SystemBytes != 500 || mainSnap.MessagesBytes != 120 {
		t.Fatalf("main agent evicted or mutated: %+v", mainSnap)
	}
	tr.AddMessages("ephemeral", 42)
	tr.Delete("ephemeral")
	if got := tr.Snapshot("ephemeral"); got.Any() {
		t.Fatalf("deleted agent still tracked: %+v", got)
	}
}

func TestByteTrackerDeleteCleansOrderAndAvoidsPrematureEviction(t *testing.T) {
	t.Parallel()
	var tr ByteTracker
	for i := range maxTrackedAgents * 3 {
		id := "churn-" + string(rune('A'+(i/26)%26)) + string(rune('a'+i%26))
		tr.AddMessages(id, 1)
		tr.Delete(id)
	}
	if len(tr.order) != 0 || len(tr.byAgent) != 0 {
		t.Fatalf("after churn len(order)=%d len(byAgent)=%d, want 0", len(tr.order), len(tr.byAgent))
	}

	tr.AddMessages("reused", 10)
	tr.Delete("reused")
	for i := range maxTrackedAgents - 1 {
		tr.AddMessages("filler-"+string(rune('A'+i/26))+string(rune('a'+i%26)), 5)
	}
	tr.AddMessages("reused", 99)
	tr.AddMessages("overflow", 7)
	if got := tr.Snapshot("reused").MessagesBytes; got != 99 {
		t.Fatalf("re-added agent prematurely evicted: got %d, want 99", got)
	}
	if len(tr.byAgent) > maxTrackedAgents || len(tr.order) > maxTrackedAgents {
		t.Fatalf("bounds exceeded: byAgent=%d order=%d", len(tr.byAgent), len(tr.order))
	}

	tr.Compact("never-tracked", 0)
	if _, ok := tr.byAgent["never-tracked"]; ok {
		t.Fatalf("Compact with summaryBytes=0 should not allocate untracked agent")
	}
}

func TestContractVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "contract_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vec struct {
		CompactionTriggers []struct {
			Raw  string `json:"raw"`
			Want string `json:"want"`
		} `json:"compaction_triggers"`
		SkillPaths []struct {
			Path string `json:"path"`
			Want string `json:"want"`
		} `json:"skill_paths"`
		PromptSkills []struct {
			Text string   `json:"text"`
			Want []string `json:"want"`
		} `json:"prompt_skills"`
		ToolSkills []struct {
			Tool  string         `json:"tool"`
			Input map[string]any `json:"input"`
			Want  string         `json:"want"`
		} `json:"tool_skills"`
	}
	if err := json.Unmarshal(raw, &vec); err != nil {
		t.Fatal(err)
	}
	for _, tc := range vec.CompactionTriggers {
		if got := NormalizeCompactionTrigger(tc.Raw, nil); got != tc.Want {
			t.Errorf("NormalizeCompactionTrigger(%q) = %q, want %q", tc.Raw, got, tc.Want)
		}
	}
	for _, tc := range vec.SkillPaths {
		if got := ExtractSkillFromPath(tc.Path); got != tc.Want {
			t.Errorf("ExtractSkillFromPath(%q) = %q, want %q", tc.Path, got, tc.Want)
		}
	}
	for _, tc := range vec.PromptSkills {
		got := ExtractPromptSkills(tc.Text)
		if !slices.Equal(got, tc.Want) {
			t.Errorf("ExtractPromptSkills(%q) = %v, want %v", tc.Text, got, tc.Want)
		}
	}
	for _, tc := range vec.ToolSkills {
		got, _ := ExtractToolSkill(tc.Tool, tc.Input)
		if got != tc.Want {
			t.Errorf("ExtractToolSkill(%q, %v) = %q, want %q", tc.Tool, tc.Input, got, tc.Want)
		}
	}
}

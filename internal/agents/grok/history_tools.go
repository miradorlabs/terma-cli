package grok

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type grokTool struct {
	id, name        string
	endLine         int64
	callAt, endAt   int64
	input, xaiInput json.RawMessage
	locations       []string
	status          string
	output          json.RawMessage
	notRun          string
	inherited       bool
	filePath        string
	childCallAttrs  map[string]any
}

var (
	grokFileTools = map[string]bool{"read_file": true, "search_replace": true, "write": true, "edit_file": true, "create_file": true, "delete_file": true, "multi_edit": true}
	grokEditTools = map[string]bool{"search_replace": true, "write": true}
)

func (r *grokReplay) prep(t *grokTool) {
	t.filePath, t.childCallAttrs = "", nil
	if t.name == toolSpawnSubagent {
		if attrs, child, err := parseSubagentCall(t.output, r.id, t.id); err == nil {
			t.childCallAttrs = attrs
			r.launched[child] = true
		}
	}
	if !grokFileTools[t.name] {
		return
	}
	targets := map[string]bool{}
	for _, path := range explicitPaths(t) {
		if abs, ok := resolveGrokPath(r.home, r.summary.Info.Cwd, path); ok {
			targets[targetKey(abs)] = true
		}
	}
	if len(targets) == 1 {
		for abs := range targets {
			t.filePath = abs
		}
	}
}

func (r *grokReplay) toolRecords(t *grokTool, model, promptID string, native func(int64, int64, int64, string, ...*commonpb.KeyValue) grokRec) []grokRec {
	if t.status == "" {
		return nil
	}
	ids := []*commonpb.KeyValue{grokKV("tool_name", t.name), grokKV("tool_use_id", t.id)}
	switch t.notRun {
	case "":
	case "rejected":
		return []grokRec{native(t.endLine, 0, t.endAt, "grok_code.tool_decision", append(ids, grokKV("decision", "deny"), grokKV("source", "user_reject"))...)}
	default:
		return nil
	}
	failed := t.status != "completed" || untypedError(t.output) != ""
	outcome := "success"
	if failed {
		outcome = "error"
	}
	attrs := append(ids, grokKV("model", model), grokKV("success", !failed), grokKV("outcome", outcome), grokKV("duration_ms", max(0, t.endAt-t.callAt)/1e6))
	if ext := strings.TrimPrefix(filepath.Ext(cmp.Or(t.filePath, firstOf(t.locations))), "."); ext != "" && len(ext) <= 16 {
		attrs = append(attrs, grokKV("file_extension", ext))
	}
	if t.filePath != "" {
		attrs = append(attrs, grokKV("file_path", t.filePath))
	}
	skillName := ""
	if !failed {
		skillName = detectGrokToolSkill(t)
		if skillName != "" {
			attrs = append(attrs, grokKV(semconv.TermaSkillNameKey, skillName), grokKV(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool))
		}
	}
	attrs = append(attrs, toolContent(t)...)
	recs := []grokRec{native(t.endLine, 0, t.endAt, "grok_code.tool_result", attrs...)}
	if skillName != "" {
		recs = append(recs, r.skillSuppRec(t.endLine, 4, t.endAt, skillName, semconv.TermaSkillSourceTool, t.name, t.id, promptID))
	}
	if !failed && t.filePath != "" && grokEditTools[t.name] && (t.name != "search_replace" || editsApplied(t.output)) {
		extra := map[string]any{semconv.GenAIToolNameKey: t.name, semconv.GenAIToolCallIDKey: t.id, semconv.TermaFilesPathsKey: []string{t.filePath}}
		if kind := r.subagentType(); kind != "" {
			extra = hookrun.AgentAttrs(extra, r.id, kind)
		}
		r.identity().ApplyMap(extra)
		recs = append(recs, grokRec{event: semconv.TermaFilesTouchedEvent, line: t.endLine, sub: 1, at: t.endAt, attrs: r.suppAttrs(extra)})
	}
	if t.childCallAttrs != nil {
		recs = append(recs, grokRec{event: semconv.TermaSubagentCallEvent, line: t.endLine, sub: 2, at: t.endAt, attrs: r.suppAttrs(t.childCallAttrs)})
	}
	if t.name == toolTaskOutput || t.name == toolKillTask {
		want := map[string]string{toolTaskOutput: "TaskOutput", toolKillTask: "KillTask"}[t.name]
		for _, ev := range parseSubagentEnds(t.output, want, r.id, r.linkedChild) {
			child, _ := ev.Attrs[semconv.TermaAgentIDKey].(string)
			if child != "" {
				recs = append(recs, grokRec{event: semconv.TermaSubagentEndEvent, line: t.endLine, sub: 3, at: t.endAt, attrs: r.suppAttrs(ev.Attrs), child: child})
			}
		}
	}
	return recs
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func untypedError(raw json.RawMessage) string {
	var e struct {
		Type    *string `json:"type"`
		Error   string  `json:"error"`
		Message string  `json:"message"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Type != nil {
		return ""
	}
	switch {
	case e.Error != "" && e.Message != "":
		return e.Error + ": " + e.Message
	case e.Error != "":
		return e.Error
	}
	return e.Message
}

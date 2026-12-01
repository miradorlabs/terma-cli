package grok

import (
	"bytes"
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const grokListedMax = 1 << 16

type grokTool struct {
	id, name          string
	callLine, endLine int64
	callAt, endAt     int64
	input, xaiInput   json.RawMessage
	locations         []string
	status            string
	output            json.RawMessage
	notRun            string
	inherited, judged bool
	verdict           grokVerdict
	filePath          string
	child             string
	childVerdict      grokChildVerdict
	childCallAttrs    map[string]any
}

var (
	grokFileTools   = map[string]bool{"read_file": true, "search_replace": true, "write": true, "edit_file": true, "create_file": true, "delete_file": true, "multi_edit": true}
	grokEditTools   = map[string]bool{"search_replace": true, "write": true}
	grokSearchTools = map[string]bool{"grep": true, "glob": true, "list_dir": true, "file_search": true}
)

func (r *grokReplay) judge(t *grokTool) {
	if t.judged {
		return
	}
	t.judged = true
	if r.mode == grokCount {
		r.prepCount(t)
		return
	}
	t.verdict = r.toolVerdict(t)
	if t.verdict != grokAllow {
		t.filePath = ""
	}
	if t.verdict == grokTaint {
		r.tainted = true
	}
}

func (r *grokReplay) toolVerdict(t *grokTool) grokVerdict {
	cwd := r.summary.Info.Cwd
	switch {
	case grokFileTools[t.name]:
		paths, ok := explicitPaths(t)
		if !ok || len(paths) == 0 {
			return grokTaint
		}
		v, targets, collected := grokAllow, map[string]bool{}, true
		for _, path := range paths {
			pv, owner, abs := r.paths.judge(cwd, path, false, false)
			v, collected = max(v, pv), collected && owner == grokOwnerCollected
			targets[targetKey(abs)] = true
		}
		if len(targets) == 1 && collected {
			for key := range targets {
				t.filePath = key
			}
		}
		return v
	case grokSearchTools[t.name]:
		return r.searchVerdict(t, cwd)
	case t.name == "run_terminal_command":
		return r.shellVerdict(t, cwd)
	case t.name == toolSpawnSubagent:
		return r.spawnVerdict(t)
	case t.name == toolTaskOutput || t.name == toolKillTask:
		return r.taskVerdict(t)
	}
	raws := []json.RawMessage{t.input, t.xaiInput}
	if t.name == "use_tool" {
		var in struct {
			ToolInput json.RawMessage `json:"tool_input"`
		}
		if len(t.input) > 0 && json.Unmarshal(t.input, &in) != nil {
			return grokTaint
		}
		raws = append(raws, in.ToolInput)
	}
	paths := t.locations
	for _, raw := range raws {
		found, complete := scanPathStrings(raw)
		if !complete {
			return grokTaint
		}
		paths = append(paths, found...)
	}
	return r.scannedVerdict(cwd, paths)
}

func (r *grokReplay) scannedVerdict(cwd string, paths []string) grokVerdict {
	v := grokAllow
	for _, p := range paths {
		pv, _, _ := r.paths.judge(cwd, p, false, false)
		v = max(v, pv)
	}
	return v
}

func (r *grokReplay) searchVerdict(t *grokTool, cwd string) grokVerdict {
	paths, ok := explicitPaths(t)
	if !ok {
		return grokTaint
	}
	if len(paths) == 0 {
		paths = []string{cwd}
	}
	v := grokAllow
	base := ""
	for _, path := range paths {
		pv, _, abs := r.paths.judge(cwd, path, true, false)
		v, base = max(v, pv), cmp.Or(base, abs)
	}
	if info, err := os.Stat(base); err == nil && !info.IsDir() {
		base = filepath.Dir(base)
	}
	if v == grokTaint || len(t.output) == 0 || string(t.output) == "null" {
		return v
	}
	var out struct {
		Type        string          `json:"type"`
		FileMatches []grokLocation  `json:"file_matches"`
		Stdout      json.RawMessage `json:"stdout"`
		Content     json.RawMessage `json:"Content"`
	}
	if json.Unmarshal(t.output, &out) != nil {
		out.Type = ""
	}
	var listed []string
	switch out.Type {
	case "GrepSearch":
		if len(out.FileMatches) == 0 && nonEmptyJSON(out.Stdout) {
			return grokTaint
		}
		for _, m := range out.FileMatches {
			listed = append(listed, m.Path)
		}
	case "ListDir":
		var dir struct {
			Root    string `json:"absolute_root_path"`
			Content string `json:"content"`
		}
		if json.Unmarshal(out.Content, &dir) != nil {
			return grokTaint
		}
		if dir.Root != "" {
			base = dir.Root
			listed = append(listed, dir.Root)
		}
		listed = append(listed, listedEntries(dir.Content)...)
	default:
		listed = outputPaths(t.output, base)
	}
	if len(listed) > grokListedMax {
		return grokTaint
	}
	for _, p := range listed {
		pv, _, _ := r.paths.judge(base, p, false, false)
		v = max(v, pv)
	}
	return v
}

func nonEmptyJSON(raw json.RawMessage) bool {
	s := string(bytes.TrimSpace(raw))
	return s != "" && s != "null" && s != "[]" && s != `""`
}

func listedEntries(tree string) []string {
	var stack, out []string
	for _, line := range strings.Split(tree, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		name, ok := strings.CutPrefix(trimmed, "- ")
		if !ok || name == "" {
			continue
		}
		depth := (len(line) - len(trimmed)) / 2
		if depth == 0 {
			stack = []string{strings.TrimSuffix(name, "/")}
			continue
		}
		if len(stack) < depth {
			continue
		}
		stack = stack[:depth]
		path := stack[depth-1] + "/" + strings.TrimSuffix(name, "/")
		out = append(out, path)
		if strings.HasSuffix(name, "/") {
			stack = append(stack, path)
		}
	}
	return out
}

func outputPaths(raw json.RawMessage, base string) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var out []string
	var walk func(any, int)
	walk = func(x any, depth int) {
		if depth > 64 || len(out) > grokListedMax {
			return
		}
		switch t := x.(type) {
		case string:
			for _, line := range strings.Split(t, "\n") {
				line = strings.TrimSpace(line)
				switch {
				case pathLike(line):
					out = append(out, line)
				case line != "" && base != "":
					if _, err := os.Lstat(filepath.Join(base, strings.Split(line, "/")[0])); err == nil {
						out = append(out, line)
					}
				}
			}
		case []any:
			for _, e := range t {
				walk(e, depth+1)
			}
		case map[string]any:
			for _, e := range t {
				walk(e, depth+1)
			}
		}
	}
	walk(v, 0)
	return out
}

func (r *grokReplay) taskVerdict(t *grokTool) grokVerdict {
	var in struct {
		TaskID  string   `json:"task_id"`
		TaskIDs []string `json:"task_ids"`
	}
	if len(t.input) > 0 && decodeGrokJSON(t.input, &in) != nil {
		return grokTaint
	}
	ids := append([]string{}, in.TaskIDs...)
	if in.TaskID != "" {
		ids = append(ids, in.TaskID)
	}
	var out struct {
		Result json.RawMessage `json:"Result"`
	}
	if json.Unmarshal(t.output, &out) == nil && len(out.Result) > 0 {
		var one struct {
			TaskID string `json:"task_id"`
		}
		var many []struct {
			TaskID string `json:"task_id"`
		}
		if json.Unmarshal(out.Result, &one) == nil && one.TaskID != "" {
			ids = append(ids, one.TaskID)
		} else if json.Unmarshal(out.Result, &many) == nil {
			for _, m := range many {
				ids = append(ids, m.TaskID)
			}
		}
	}
	if len(ids) == 0 {
		return grokTaint
	}
	v := grokAllow
	for _, id := range ids {
		tv, known := r.tasks[id]
		if !known {
			tv = grokTaint
			if r.linkedChild(id) {
				tv = r.childOf(id, nil).verdict()
			}
		}
		v = max(v, tv)
	}
	return v
}

func (r *grokReplay) toolRecords(t *grokTool, model string, native func(int64, int64, int64, string, ...*commonpb.KeyValue) grokRec) []grokRec {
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
	if t.verdict == grokAllow {
		if ext := strings.TrimPrefix(filepath.Ext(cmp.Or(t.filePath, firstOf(t.locations))), "."); ext != "" && len(ext) <= 16 {
			attrs = append(attrs, grokKV("file_extension", ext))
		}
		if t.filePath != "" {
			attrs = append(attrs, grokKV("file_path", t.filePath))
		}
		if !r.tainted {
			attrs = append(attrs, toolContent(t)...)
		}
	}
	recs := []grokRec{native(t.endLine, 0, t.endAt, "grok_code.tool_result", attrs...)}
	if !failed && t.verdict == grokAllow && t.filePath != "" && grokEditTools[t.name] && (t.name != "search_replace" || editsApplied(t.output)) {
		extra := map[string]any{semconv.GenAIToolNameKey: t.name, semconv.GenAIToolCallIDKey: t.id, semconv.TermaFilesPathsKey: []string{t.filePath}}
		if kind := r.subagentType(); kind != "" {
			extra = hookrun.AgentAttrs(extra, r.id, kind)
		}
		recs = append(recs, grokRec{event: semconv.TermaFilesTouchedEvent, line: t.endLine, sub: 1, at: t.endAt, attrs: r.suppAttrs(extra)})
	}
	if t.childCallAttrs != nil && t.childVerdict.sameTeam {
		recs = append(recs, grokRec{event: semconv.TermaSubagentCallEvent, line: t.endLine, sub: 2, at: t.endAt, attrs: r.suppAttrs(t.childCallAttrs)})
	}
	if t.name == toolTaskOutput || t.name == toolKillTask {
		want := map[string]string{toolTaskOutput: "TaskOutput", toolKillTask: "KillTask"}[t.name]
		for _, ev := range parseSubagentEnds(t.output, want, r.id, r.sameTeamChild) {
			child, _ := ev.Attrs[semconv.TermaAgentIDKey].(string)
			if child == "" || r.ended[child] {
				continue
			}
			r.ended[child] = true
			recs = append(recs, grokRec{event: semconv.TermaSubagentEndEvent, line: t.endLine, sub: 3, at: t.endAt, attrs: r.suppAttrs(ev.Attrs)})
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

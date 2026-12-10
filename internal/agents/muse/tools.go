package muse

import (
	"cmp"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/applypatch"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var editTools = map[string]bool{"write_file": true, "edit_file": true, "apply_patch": true}

type target struct {
	path  string
	isDir bool
}

func toolArgs(raw string) (map[string]json.RawMessage, bool) {
	var args map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &args) != nil || args == nil {
		return nil, false
	}
	return args, true
}

func argString(args map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := args[key]
	if !ok || string(raw) == "null" {
		return "", true
	}
	var s string
	return s, json.Unmarshal(raw, &s) == nil
}

func targetsOf(name, raw, workspace string) ([]target, bool) {
	switch name {
	case "read_file", "write_file", "edit_file", "apply_patch", "search", "bash":
	default:
		return nil, true
	}
	args, ok := toolArgs(raw)
	if !ok {
		return nil, false
	}
	var out []target
	add := func(key string, dir bool) bool {
		s, ok := argString(args, key)
		if ok && s != "" {
			out = append(out, target{path: s, isDir: dir})
		}
		return ok
	}
	switch name {
	case "read_file", "write_file", "edit_file":
		if !add("path", false) || len(out) == 0 {
			return nil, false
		}
	case "apply_patch":
		if !add("path", false) {
			return nil, false
		}
		patch, ok := argString(args, "patch")
		if !ok {
			return nil, false
		}
		for _, p := range applypatch.Paths(patch) {
			out = append(out, target{path: p})
		}
		if len(out) == 0 {
			return nil, false
		}
	case "search":
		if !add("path", true) {
			return nil, false
		}
		if raw, ok := args["paths"]; ok && string(raw) != "null" {
			var paths []string
			if json.Unmarshal(raw, &paths) != nil {
				return nil, false
			}
			for _, p := range paths {
				out = append(out, target{path: p, isDir: true})
			}
		}
	case "bash":
		if !add("workdir", true) {
			return nil, false
		}
	}
	if name == "search" || name == "bash" {
		if len(out) == 0 {
			out = append(out, target{path: workspace, isDir: true})
		}
	}
	return out, true
}

func (p *parser) admits(name, raw string) bool {
	if p.rule.admit == nil {
		return false
	}
	targets, ok := targetsOf(name, raw, p.c.Workspace)
	if !ok {
		return false
	}
	for _, t := range targets {
		if t.path == "" || !p.rule.admit(p.c.Workspace, t.path, t.isDir) {
			return false
		}
	}
	return true
}

func editPaths(name, raw, workspace string) []string {
	if !editTools[name] {
		return nil
	}
	targets, ok := targetsOf(name, raw, workspace)
	if !ok {
		return nil
	}
	var out []string
	for _, t := range targets {
		path := t.path
		if strings.HasPrefix(path, "~") {
			continue
		}
		if !filepath.IsAbs(path) {
			if workspace == "" {
				continue
			}
			path = filepath.Join(workspace, path)
		}
		out = append(out, filepath.Clean(path))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (p *parser) calls(name, run string, calls []toolCall) {
	s := p.c.stream(name)
	for _, tc := range calls {
		s.Bytes.ToolsBytes += int64(len(tc.Name) + len(tc.Args))
		if tc.CallID == "" || len(s.Calls) >= maxPendingCalls {
			continue
		}
		c := &call{Name: tc.Name, Run: run, Edits: editPaths(tc.Name, tc.Args, p.c.Workspace)}
		if p.admits(tc.Name, tc.Args) {
			c.PathAdmitted = true
			skill, ok := contexttelemetry.ExtractToolSkill(tc.Name, tc.Args)
			c.SkillLoaded = ok
			if p.rule.tools {
				c.Admit, c.Args, c.Skill = true, tc.Args, skill
			}
		}
		s.Calls[tc.CallID] = c
	}
}

func (p *parser) effect(name string, e envelope) {
	ef, ok := decodeRecord[effect](e.Payload)
	if !ok {
		return
	}
	c := p.c.stream(name).Calls[ef.CallID]
	if c == nil {
		return
	}
	switch ef.Kind {
	case "started":
		c.Started = e.RecordedAt
	case "terminal":
		c.Ended, c.Outcome = e.RecordedAt, ef.Outcome.Kind
	}
}

func toolStatus(c *call, text string) string {
	switch c.Outcome {
	case "failed", "cancelled", "aborted":
		return "error"
	}
	switch c.Name {
	case "bash":
		var out struct {
			ExitCode json.RawMessage `json:"exit_code"`
		}
		if json.Unmarshal([]byte(text), &out) == nil && len(out.ExitCode) > 0 {
			if code, err := strconv.ParseInt(string(out.ExitCode), 10, 64); err == nil && code != 0 {
				return "error"
			}
		}
	case "read_skill":
		if i := strings.Index(text, "<read-skill-result "); i >= 0 {
			tag := text[i:]
			if j := strings.IndexByte(tag, '>'); j >= 0 && strings.Contains(tag[:j], `status="error"`) {
				return "error"
			}
		}
	}
	if c.Outcome == "" && (strings.HasPrefix(text, "tool unavailable:") || strings.HasPrefix(text, "tool failed:")) {
		return "error"
	}
	return "completed"
}

type touchOut struct {
	at    time.Time
	tool  string
	paths []string
	extra map[string]any
}

func (p *parser) results(name string, e envelope, results []toolResult) bool {
	s := p.c.stream(name)
	sid := p.sessionOf(name)
	id := p.agentIdentity(name)
	var done []string
	for _, res := range results {
		c := s.Calls[res.CallID]
		if c == nil || res.CallID == "" || slices.Contains(done, res.CallID) {
			continue
		}
		at := e.at()
		if c.Ended > 0 {
			at = time.UnixMicro(c.Ended).UTC()
		}
		status := toolStatus(c, res.Text)
		pathAdmitted := (c.PathAdmitted || c.Admit) && p.rule.admit != nil
		if c.Admit {
			pathAdmitted = p.admits(c.Name, c.Args)
		}
		admit := c.Admit && p.rule.tools && pathAdmitted
		resultSkill := ""
		if status == "completed" {
			resultSkill = contexttelemetry.ExtractSkillFromResultXML(res.Text)
		}
		skillLoaded := status == "completed" && pathAdmitted && (c.SkillLoaded || c.Skill != "" || resultSkill != "")
		skill := ""
		if admit && skillLoaded {
			skill = cmp.Or(c.Skill, resultSkill)
		}
		attrs := evidenceAttrs()
		label(attrs, semconv.TermaMainAgentVersionKey, p.c.Version)
		label(attrs, semconv.GenAIToolCallIDKey, res.CallID)
		label(attrs, semconv.GenAIToolNameKey, c.Name)
		p.turn(attrs, name, c.Run)
		label(attrs, semconv.GenAIRequestModelKey, p.model(name))
		attrs[semconv.TermaOperationStatusKey] = status
		id.ApplyMap(attrs)
		if skillLoaded {
			attrs[semconv.TermaSkillSourceKey] = semconv.TermaSkillSourceTool
			label(attrs, semconv.TermaSkillNameKey, skill)
		}
		if c.Started > 0 && c.Ended >= c.Started {
			attrs[semconv.TermaOperationDurationMsKey] = (c.Ended - c.Started) / 1000
		}
		if admit {
			if args, ok := cutArguments(c.Args); ok {
				attrs[semconv.GenAIToolCallArgumentsKey] = args
			}
		}
		evs := []spool.Event{{Name: semconv.TermaToolCallEvent, SessionID: sid, Time: at, Attrs: attrs}}
		if admit && res.Text != "" {
			result := evidenceAttrs()
			label(result, semconv.GenAIToolCallIDKey, res.CallID)
			p.turn(result, name, c.Run)
			id.ApplyMap(result)
			result[semconv.GenAIToolCallResultKey] = cutResult(res.Text)
			evs = append(evs, spool.Event{Name: semconv.TermaToolResultEvent, SessionID: sid, Time: at, Attrs: result})
		}
		if !p.send(evs...) {
			return false
		}
		if contexttelemetry.IsFileReadTool(c.Name) {
			s.Bytes.FilesBytes += int64(len(res.Text))
		} else {
			s.Bytes.ToolsBytes += int64(len(res.Text))
		}
		if skillLoaded {
			if !p.emitToolSkill(name, at, skill, c.Name, res.CallID, c.Run) {
				return false
			}
		}
		if status == "completed" && editTools[c.Name] && len(c.Edits) > 0 {
			extra := map[string]any{}
			label(extra, semconv.GenAIToolCallIDKey, res.CallID)
			p.turn(extra, name, c.Run)
			id.ApplyMap(extra)
			if !p.touch(sid, touchOut{at: at, tool: c.Name, paths: c.Edits, extra: extra}) {
				return false
			}
		}
		done = append(done, res.CallID)
	}
	for _, id := range done {
		delete(s.Calls, id)
	}
	return true
}

func (p *parser) touch(sid string, t touchOut) bool {
	if p.quiet {
		return true
	}
	return p.out.touch(sid, t.at, t.tool, t.paths, t.extra, p.c.Boundary > 0 && t.at.UnixMicro() <= p.c.Boundary)
}

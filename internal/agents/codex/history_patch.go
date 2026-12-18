package codex

import (
	"cmp"
	"encoding/json"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type codexFileChange struct {
	Type string `json:"type"`
	Move string `json:"move_path"`
}

func (p *codexHistoryParser) emitFileChange(raw json.RawMessage, id, status string, call codexPendingCall, durationMs int64, ts time.Time) error {
	var pl struct {
		Item struct {
			Changes map[string]codexFileChange `json:"changes"`
			Stdout  string                     `json:"stdout"`
			Stderr  string                     `json:"stderr"`
		} `json:"item"`
	}
	var args string
	var synthesized bool
	if json.Unmarshal(raw, &pl) == nil {
		if status == "completed" && len(pl.Item.Changes) > 0 {
			paths := slices.Sorted(maps.Keys(pl.Item.Changes))
			for _, path := range paths {
				if dest := pl.Item.Changes[path].Move; dest != "" {
					paths = append(paths, dest)
				}
			}
			p.segGit = append(p.segGit, agents.HistoryGit{Tool: codexTool, Edits: paths, At: ts, CallID: id, Name: "apply_patch"})
		}
		if call.Name == "apply_patch" {
			args = call.Arguments
			if durationMs < 0 && !call.At.IsZero() && !ts.Before(call.At) {
				durationMs = ts.Sub(call.At).Milliseconds()
			}
		}
		if args == "" {
			args, synthesized = p.patchArguments(pl.Item.Changes)
		}
	}
	if synthesized {
		p.bytes.AddTools("", int64(len(args)))
	}
	success := status == "completed"
	body := cmp.Or(pl.Item.Stderr, pl.Item.Stdout)
	out := body
	if success {
		body = cmp.Or(pl.Item.Stdout, pl.Item.Stderr)
		seconds := math.Round(float64(max(durationMs, 0))/100) / 10
		out = "Exit code: 0\nWall time: " + strconv.FormatFloat(seconds, 'f', -1, 64) + " seconds\nOutput:\n" + body
	}
	p.bytes.AddToolResult("", "apply_patch", int64(len(body)))
	return p.emitToolResult(id, "apply_patch", args, out, codexContentLimit, success, durationMs, p.traceBytes, ts)
}

func (p *codexHistoryParser) patchArguments(changes map[string]codexFileChange) (string, bool) {
	var lines []string
	for _, file := range slices.Sorted(maps.Keys(changes)) {
		change := changes[file]
		name := patchPath(p.segCwd, file)
		if name == "" {
			continue
		}
		switch change.Type {
		case "add":
			lines = append(lines, "*** Add File: "+name)
		case "delete":
			lines = append(lines, "*** Delete File: "+name)
		case "update":
			lines = append(lines, "*** Update File: "+name)
			if dest := patchPath(p.segCwd, change.Move); dest != "" {
				lines = append(lines, "*** Move to: "+dest)
			}
		}
	}
	if len(lines) == 0 {
		return "", false
	}
	if len(p.pendingCalls) == 1 {
		for id, call := range p.pendingCalls {
			if call.Name == "exec" {
				if call.Patch == nil {
					call.Patch = literalPatch(call.Arguments)
					p.pendingCalls[id] = call
				}
				if call.Patch.text != "" && slices.Equal(call.Patch.headers, slices.Sorted(slices.Values(lines))) {
					return call.Patch.text, false
				}
			}
		}
	}
	return "*** Begin Patch\n" + strings.Join(lines, "\n") + "\n*** End Patch", true
}

func patchPath(cwd, file string) string {
	if file == "" || strings.ContainsAny(file, "\r\n") {
		return ""
	}
	if filepath.IsAbs(file) {
		rel, err := filepath.Rel(cwd, file)
		if err != nil {
			return ""
		}
		file = rel
	}
	if !filepath.IsLocal(file) {
		return ""
	}
	return filepath.ToSlash(file)
}

type codexPatchLiteral struct {
	text    string
	headers []string
}

func literalPatch(script string) *codexPatchLiteral {
	candidate := &codexPatchLiteral{}
	_, arg, ok := strings.Cut(script, "tools.apply_patch(")
	if !ok || strings.Contains(arg, "tools.apply_patch(") {
		return candidate
	}
	arg = strings.TrimSpace(arg)
	var patch string
	if strings.HasPrefix(arg, "`") {
		var tail string
		patch, tail, ok = strings.Cut(arg[1:], "`")
		if !ok || !strings.HasPrefix(strings.TrimSpace(tail), ")") || strings.Contains(patch, "${") || strings.Contains(patch, "\\") {
			return candidate
		}
	} else {
		dec := json.NewDecoder(strings.NewReader(arg))
		if dec.Decode(&patch) != nil || !strings.HasPrefix(strings.TrimSpace(arg[dec.InputOffset():]), ")") {
			return candidate
		}
	}
	if !strings.HasPrefix(patch, "*** Begin Patch\n") || !strings.HasSuffix(strings.TrimSpace(patch), "*** End Patch") {
		return candidate
	}
	var got []string
	for line := range strings.SplitSeq(patch, "\n") {
		if strings.HasPrefix(line, "*** ") && strings.Contains(line, ": ") {
			got = append(got, line)
		}
	}
	slices.Sort(got)
	candidate.text, candidate.headers = patch, got
	return candidate
}

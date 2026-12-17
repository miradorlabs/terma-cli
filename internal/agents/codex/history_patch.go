package codex

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type codexFileChange struct {
	Type string `json:"type"`
	Move string `json:"move_path"`
}

func (p *codexHistoryParser) emitFileChange(raw json.RawMessage, id, status string, call codexPendingCall, ts time.Time) error {
	if p.scanOnly {
		return p.emitScanRecord(ts)
	}
	var pl struct {
		Item struct {
			Changes map[string]codexFileChange `json:"changes"`
			Stdout  string                     `json:"stdout"`
			Stderr  string                     `json:"stderr"`
		} `json:"item"`
	}
	var args string
	if json.Unmarshal(raw, &pl) == nil {
		if call.Name == "apply_patch" {
			args = call.Arguments
		}
		if args == "" {
			args = p.patchArguments(pl.Item.Changes)
		}
	}
	code := 0
	if status != "completed" {
		code = 1
	}
	body := cmp.Or(pl.Item.Stdout, pl.Item.Stderr)
	if call.Name != "apply_patch" || call.Arguments == "" {
		p.bytes.AddTools("", int64(len(args)))
	}
	p.bytes.AddToolResult("", "apply_patch", int64(len(body)))
	out := fmt.Sprintf("Exit code: %d\nWall time: 0 seconds\nOutput:\n%s", code, body)
	return p.emitToolResult(id, "apply_patch", args, out, codexContentLimit, code == 0, -1, p.traceBytes, ts)
}

func (p *codexHistoryParser) patchArguments(changes map[string]codexFileChange) string {
	var lines []string
	for _, file := range slices.Sorted(maps.Keys(changes)) {
		change := changes[file]
		name := patchPath(p.cwd, file)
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
			if dest := patchPath(p.cwd, change.Move); dest != "" {
				lines = append(lines, "*** Move to: "+dest)
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if len(p.pendingCalls) == 1 {
		for _, call := range p.pendingCalls {
			if call.Name == "exec" {
				if patch := literalPatch(call.Arguments, lines); patch != "" {
					return patch
				}
			}
		}
	}
	return "*** Begin Patch\n" + strings.Join(lines, "\n") + "\n*** End Patch"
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

func literalPatch(script string, headers []string) string {
	_, arg, ok := strings.Cut(script, "tools.apply_patch(")
	if !ok || strings.Contains(arg, "tools.apply_patch(") {
		return ""
	}
	arg = strings.TrimSpace(arg)
	var patch string
	if strings.HasPrefix(arg, "`") {
		var tail string
		patch, tail, ok = strings.Cut(arg[1:], "`")
		if !ok || !strings.HasPrefix(strings.TrimSpace(tail), ")") || strings.Contains(patch, "${") || strings.Contains(patch, "\\") {
			return ""
		}
	} else if json.NewDecoder(strings.NewReader(arg)).Decode(&patch) != nil {
		return ""
	}
	if !strings.HasPrefix(patch, "*** Begin Patch\n") || !strings.HasSuffix(strings.TrimSpace(patch), "*** End Patch") {
		return ""
	}
	var got []string
	for line := range strings.SplitSeq(patch, "\n") {
		if strings.HasPrefix(line, "*** ") && strings.Contains(line, ": ") {
			got = append(got, line)
		}
	}
	slices.Sort(got)
	if slices.Equal(got, slices.Sorted(slices.Values(headers))) {
		return patch
	}
	return ""
}

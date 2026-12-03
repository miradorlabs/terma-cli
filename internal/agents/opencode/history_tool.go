//go:build !windows

package opencode

import (
	"cmp"
	"encoding/json"
	"math"
	"strings"
)

type toolMeta struct {
	Exit      *float64 `json:"exit"`
	SessionID string   `json:"sessionID"`
	Files     []struct {
		File     string `json:"file"`
		FilePath string `json:"filePath"`
		MovePath string `json:"movePath"`
		Patch    string `json:"patch"`
	} `json:"files"`
}

type toolInput struct {
	Path     string `json:"path"`
	FilePath string `json:"filePath"`
}

type contentItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func joinTexts(raw json.RawMessage, sep string, skipEmpty bool) string {
	var items []contentItem
	if len(raw) == 0 || json.Unmarshal(raw, &items) != nil {
		return ""
	}
	var texts []string
	for _, it := range items {
		if it.Type == "text" && (!skipEmpty || it.Text != "") {
			texts = append(texts, it.Text)
		}
	}
	return strings.Join(texts, sep)
}

func blockedByRule(msg string) bool {
	return msg == "" || strings.HasPrefix(msg, blockedRefusal) || strings.HasPrefix(msg, ruleRefusal)
}

func toolOutcome(st toolState) (status, denial, output string) {
	if st.Status == "completed" {
		var items []contentItem
		if json.Unmarshal(st.Content, &items) == nil && len(items) > 0 {
			return "completed", "", joinTexts(st.Content, "\n", false)
		}
		var s string
		_ = json.Unmarshal(st.Output, &s)
		return "completed", "", s
	}
	var text string
	if json.Unmarshal(st.Error, &text) == nil {
		switch {
		case strings.HasPrefix(text, ruleRefusal):
			return "denied", "rule", text
		case strings.HasPrefix(text, askRefusal):
			return "denied", "ask", text
		}
		return "error", "", text
	}
	var obj struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(st.Error, &obj)
	switch {
	case obj.Type == "permission.rejected" && blockedByRule(obj.Message):
		return "denied", "rule", obj.Message
	case obj.Type == "permission.rejected", obj.Type == "aborted" && obj.Message == declinedRefusal:
		return "denied", "ask", obj.Message
	}
	return "error", "", obj.Message
}

func toolRawFiles(name string, input json.RawMessage, meta toolMeta) []string {
	var raw []string
	switch name {
	case "read", "write", "edit":
		var in toolInput
		if json.Unmarshal(input, &in) == nil {
			raw = append(raw, cmp.Or(in.Path, in.FilePath))
		}
	case "apply_patch", "patch":
		for _, f := range meta.Files {
			raw = append(raw, f.File, f.FilePath, f.MovePath)
			if m := patchIndex.FindStringSubmatch(f.Patch); m != nil {
				raw = append(raw, strings.TrimSpace(m[1]))
			}
		}
	}
	return uniqueRaw(raw)
}

func buildTool(st toolState, msgID, callID, name, turn, cwd string) *ocTool {
	status, denial, output := toolOutcome(st)
	var meta toolMeta
	_ = json.Unmarshal(st.Metadata, &meta)
	t := &ocTool{
		msgID: msgID, callID: callID, name: name, turn: turn,
		status: status, denial: denial, title: st.Title, output: output,
	}
	if len(st.Input) > 0 && string(st.Input) != "null" {
		t.input = st.Input
	}
	if meta.Exit != nil && *meta.Exit == math.Trunc(*meta.Exit) && math.Abs(*meta.Exit) < 1<<53 {
		v := int64(*meta.Exit)
		t.exit = &v
	}
	if name == "task" || name == "subagent" {
		t.subagent = meta.SessionID
	}
	t.rawFiles = toolRawFiles(name, st.Input, meta)
	t.files = toolFiles(cwd, t.rawFiles)
	return t
}

func editTool(name string) bool {
	switch name {
	case "write", "edit", "apply_patch", "patch":
		return true
	}
	return false
}

//go:build !windows

package opencode

import (
	"cmp"
	"encoding/json"
	"math"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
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

func joinItems(items []contentItem, sep string, skipEmpty bool) string {
	var texts []string
	for _, it := range items {
		if it.Type == "text" && (!skipEmpty || it.Text != "") {
			texts = append(texts, it.Text)
		}
	}
	return strings.Join(texts, sep)
}

func joinTexts(raw json.RawMessage, sep string, skipEmpty bool) string {
	var items []contentItem
	if len(raw) == 0 || json.Unmarshal(raw, &items) != nil {
		return ""
	}
	return joinItems(items, sep, skipEmpty)
}

func blockedByRule(msg string) bool {
	return msg == "" || strings.HasPrefix(msg, blockedRefusal) || strings.HasPrefix(msg, ruleRefusal)
}

func toolOutcome(st toolState) (status, denial, output string) {
	if st.Status == "completed" {
		if len(st.Content) > 0 {
			var items []contentItem
			if json.Unmarshal(st.Content, &items) == nil && len(items) > 0 {
				return "completed", "", joinItems(items, "\n", false)
			}
		}
		if len(st.Output) > 0 {
			var s string
			_ = json.Unmarshal(st.Output, &s)
			return "completed", "", s
		}
		return "completed", "", ""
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

func toolFilesFromMetadata(name string) bool {
	return name == "apply_patch" || name == "patch"
}

func toolRawFiles(name string, input json.RawMessage, meta toolMeta) []string {
	var raw []string
	switch {
	case name == "read" || name == "write" || name == "edit":
		var in toolInput
		if json.Unmarshal(input, &in) == nil {
			raw = append(raw, cmp.Or(in.Path, in.FilePath))
		}
	case toolFilesFromMetadata(name):
		for _, f := range meta.Files {
			raw = append(raw, f.File, f.FilePath, f.MovePath)
			if m := patchIndex.FindStringSubmatch(f.Patch); m != nil {
				raw = append(raw, strings.TrimSpace(m[1]))
			}
		}
	}
	return uniqueRaw(raw)
}

func buildTool(st toolState, msgID, callID, name, turn, cwd string, scanOnly bool) *ocTool {
	var status, denial, output string
	if scanOnly {
		if st.Status == "completed" {
			status = "completed"
		} else {
			status = "error"
		}
	} else {
		status, denial, output = toolOutcome(st)
	}
	needSkill := status == "completed" && contexttelemetry.MayCarryToolSkill(name)
	needFiles := status == "completed" && editTool(name)
	var meta toolMeta
	if len(st.Metadata) > 0 && (!scanOnly || (needFiles && toolFilesFromMetadata(name))) {
		_ = json.Unmarshal(st.Metadata, &meta)
	}
	t := &ocTool{
		msgID: msgID, callID: callID, name: name, turn: turn,
		status: status, denial: denial, title: st.Title, output: output,
	}
	if (!scanOnly || needSkill) && len(st.Input) > 0 && string(st.Input) != "null" {
		t.input = st.Input
	}
	if !scanOnly {
		if meta.Exit != nil && *meta.Exit == math.Trunc(*meta.Exit) && math.Abs(*meta.Exit) < 1<<53 {
			v := int64(*meta.Exit)
			t.exit = &v
		}
		if name == "task" || name == "subagent" {
			t.subagent = meta.SessionID
		}
	}
	if !scanOnly || needFiles || needSkill {
		t.rawFiles = toolRawFiles(name, st.Input, meta)
	}
	if !scanOnly || (needSkill && contexttelemetry.IsFileReadTool(name)) {
		t.files = toolFiles(cwd, t.rawFiles)
	}
	return t
}

func editTool(name string) bool {
	switch name {
	case "write", "edit", "apply_patch", "patch":
		return true
	}
	return false
}

type lenientToolState struct {
	v *toolState
}

func (s *lenientToolState) UnmarshalJSON(b []byte) error {
	s.v = nil
	if len(b) == 0 || b[0] != '{' {
		return nil
	}
	var st toolState
	if json.Unmarshal(b, &st) == nil {
		s.v = &st
	}
	return nil
}

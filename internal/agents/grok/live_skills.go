package grok

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	maxLiveOpenTools  = 256
	maxLiveSeenSkills = 1024
)

var liveSkillsDir = hookrun.AgentStateDir(name, "skills")

type grokLiveTool struct {
	Name      string          `json:"name,omitempty"`
	XaiInput  json.RawMessage `json:"xai_input,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	Locations []string        `json:"locations,omitempty"`
	PromptID  string          `json:"prompt_id,omitempty"`
}

type grokLiveSkillState struct {
	Offset   int64                    `json:"offset,omitempty"`
	PromptID string                   `json:"prompt_id,omitempty"`
	Open     map[string]*grokLiveTool `json:"open,omitempty"`
	Seen     map[string]bool          `json:"seen,omitempty"`
}

func updatesPath(in *grokHookInput) string {
	p := in.TranscriptPath
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	p = filepath.Clean(p)
	if filepath.Base(p) != grokUpdatesName || filepath.Base(filepath.Dir(p)) != in.SessionID {
		return ""
	}
	return p
}

func captureLiveSkills(env hookrun.Env, r *hookrun.Repo, in *grokHookInput) {
	if env.Spool == nil {
		return
	}
	path := updatesPath(in)
	if path == "" {
		return
	}
	dir := filepath.Join(env.StateDir, liveSkillsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	statePath := filepath.Join(dir, hookrun.EvidenceID(in.SessionID)+".json")
	unlock, err := hookrun.LockEvidence(statePath + ".lock")
	if err != nil {
		return
	}
	defer unlock()
	var st grokLiveSkillState
	b, readErr := os.ReadFile(statePath)
	if readErr == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Open == nil {
		st.Open = map[string]*grokLiveTool{}
	}
	if st.Seen == nil {
		st.Seen = map[string]bool{}
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	if info.Size() < st.Offset {
		st = grokLiveSkillState{Open: map[string]*grokLiveTool{}, Seen: map[string]bool{}}
	}
	if st.Offset > 0 {
		if _, err := f.Seek(st.Offset, io.SeekStart); err != nil {
			return
		}
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	offset := st.Offset
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			if !processLiveSkillLine(bytes.TrimSpace(line), env, r, in, &st) {
				break
			}
			offset += int64(len(line))
		}
		if err != nil {
			break
		}
	}
	st.Offset = offset
	if data, err := json.Marshal(&st); err == nil {
		_ = hookrun.WriteState(statePath, data)
		if os.IsNotExist(readErr) {
			hookrun.PruneState(dir, env.Time().Add(-spool.MaxAge))
		}
	}
}

func processLiveSkillLine(raw []byte, env hookrun.Env, r *hookrun.Repo, in *grokHookInput, st *grokLiveSkillState) bool {
	if len(raw) == 0 || raw[0] != '{' {
		return true
	}
	var l grokLine
	if json.Unmarshal(raw, &l) != nil || len(l.Params.Update) == 0 {
		return true
	}
	if ev := l.Params.Meta.EventID; ev != "" && !strings.HasPrefix(ev, in.SessionID+"-") {
		return true
	}
	if uuidShape.MatchString(l.Params.Meta.PromptID) {
		st.PromptID = l.Params.Meta.PromptID
	}
	var u grokUpdate
	if json.Unmarshal(l.Params.Update, &u) != nil {
		return true
	}
	if (u.Kind != "tool_call" && u.Kind != "tool_call_update") || u.ToolCallID == "" {
		return true
	}
	tool := st.Open[u.ToolCallID]
	if tool == nil {
		if len(st.Open) >= maxLiveOpenTools {
			return true
		}
		tool = &grokLiveTool{PromptID: st.PromptID}
		st.Open[u.ToolCallID] = tool
	}
	if x := u.Meta.Tool; x != nil {
		tool.Name = cmp.Or(tool.Name, x.Name)
		if len(x.Input) > 0 && string(x.Input) != "null" {
			tool.XaiInput = x.Input
		}
	}
	if len(u.RawInput) > 0 && string(u.RawInput) != "null" && (tool.Input == nil || hasVariant(u.RawInput)) {
		tool.Input = u.RawInput
	}
	for _, loc := range u.Locations {
		if loc.Path != "" && !slices.Contains(tool.Locations, loc.Path) {
			tool.Locations = append(tool.Locations, loc.Path)
		}
	}
	status := u.status()
	if status != "completed" && status != "failed" {
		return true
	}
	if status != "completed" || u.Meta.ToolNotRun != "" || untypedError(u.RawOutput) != "" || st.Seen[u.ToolCallID] {
		delete(st.Open, u.ToolCallID)
		return true
	}
	sk := detectGrokToolSkill(&grokTool{
		name:      tool.Name,
		xaiInput:  tool.XaiInput,
		input:     tool.Input,
		locations: tool.Locations,
	})
	if sk == "" {
		delete(st.Open, u.ToolCallID)
		return true
	}
	attrs := contexttelemetry.BuildSkillLoadedAttrs(contexttelemetry.SkillLoadedEvent{
		MainAgent:      name,
		EvidenceSource: "grok_updates",
		SkillName:      sk,
		SkillSource:    semconv.TermaSkillSourceTool,
		TurnID:         cmp.Or(tool.PromptID, st.PromptID),
		ToolCallID:     u.ToolCallID,
		ToolName:       tool.Name,
		Identity:       in.liveIdentity(),
	})
	if !env.EmitFor(r, spool.Event{Name: semconv.TermaSkillLoadedEvent, SessionID: in.SessionID, Attrs: attrs}) {
		return false
	}
	delete(st.Open, u.ToolCallID)
	if len(st.Seen) < maxLiveSeenSkills {
		st.Seen[u.ToolCallID] = true
	}
	return true
}

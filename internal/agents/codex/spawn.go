package codex

import (
	"bytes"
	"context"
	"encoding/json"
)

type threadSpawn struct {
	ParentThreadID string
	Depth          int
	AgentNickname  string
	AgentPath      string
}

func parseCodexSessionSource(raw json.RawMessage) (spawn threadSpawn, isAux bool, auxKind string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return threadSpawn{}, false, ""
	}
	var source struct {
		Subagent json.RawMessage `json:"subagent"`
	}
	if json.Unmarshal(trimmed, &source) != nil || len(bytes.TrimSpace(source.Subagent)) == 0 {
		return threadSpawn{}, false, ""
	}
	subRaw := bytes.TrimSpace(source.Subagent)
	if subRaw[0] == '"' {
		var kind string
		if json.Unmarshal(subRaw, &kind) == nil && kind != "" {
			return threadSpawn{}, true, kind
		}
		return threadSpawn{}, false, ""
	}
	var sub struct {
		ThreadSpawn *struct {
			ParentThreadID string `json:"parent_thread_id"`
			Depth          int    `json:"depth"`
			AgentNickname  string `json:"agent_nickname"`
			AgentPath      string `json:"agent_path"`
		} `json:"thread_spawn"`
		Other string `json:"other"`
	}
	if json.Unmarshal(subRaw, &sub) != nil {
		return threadSpawn{}, false, ""
	}
	if sub.ThreadSpawn != nil && sub.ThreadSpawn.ParentThreadID != "" {
		return threadSpawn{
			ParentThreadID: sub.ThreadSpawn.ParentThreadID,
			Depth:          sub.ThreadSpawn.Depth,
			AgentNickname:  sub.ThreadSpawn.AgentNickname,
			AgentPath:      sub.ThreadSpawn.AgentPath,
		}, false, ""
	}
	if sub.Other != "" {
		return threadSpawn{}, true, sub.Other
	}
	return threadSpawn{}, false, ""
}

func rolloutSpawn(ctx context.Context, sessionID, transcript string) (threadSpawn, string) {
	f, status := openCodexRollout(ctx, sessionID, transcript)
	if f == nil {
		return threadSpawn{}, status
	}
	defer f.Close()
	head := make([]byte, 64<<10)
	n, _ := f.ReadAt(head, 0)
	line, _, _ := bytes.Cut(head[:n], []byte{'\n'})
	var meta struct {
		Payload struct {
			Source json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &meta) != nil {
		return threadSpawn{}, "unreadable"
	}
	spawn, _, _ := parseCodexSessionSource(meta.Payload.Source)
	if spawn.ParentThreadID == "" {
		return threadSpawn{}, "root"
	}
	return spawn, "present"
}

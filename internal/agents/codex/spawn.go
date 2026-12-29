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
			ParentThreadID string          `json:"parent_thread_id"`
			Depth          json.RawMessage `json:"depth"`
			AgentNickname  json.RawMessage `json:"agent_nickname"`
			AgentPath      json.RawMessage `json:"agent_path"`
		} `json:"thread_spawn"`
		Other json.RawMessage `json:"other"`
	}
	if json.Unmarshal(subRaw, &sub) != nil {
		return threadSpawn{}, false, ""
	}
	if s := sub.ThreadSpawn; s != nil && s.ParentThreadID != "" {
		spawn.ParentThreadID = s.ParentThreadID
		_ = json.Unmarshal(s.Depth, &spawn.Depth)
		_ = json.Unmarshal(s.AgentNickname, &spawn.AgentNickname)
		_ = json.Unmarshal(s.AgentPath, &spawn.AgentPath)
		return spawn, false, ""
	}
	if json.Unmarshal(sub.Other, &auxKind) == nil && auxKind != "" {
		return threadSpawn{}, true, auxKind
	}
	return threadSpawn{}, false, ""
}

func rolloutSpawn(ctx context.Context, sessionID, transcript string) (threadSpawn, string) {
	return spawnFrom(rolloutSource(ctx, sessionID, transcript))
}

func rolloutSource(ctx context.Context, sessionID, transcript string) (json.RawMessage, string) {
	f, status := openCodexRollout(ctx, sessionID, transcript)
	if f == nil {
		return nil, status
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
		return nil, "unreadable"
	}
	return meta.Payload.Source, ""
}

func spawnFrom(source json.RawMessage, status string) (threadSpawn, string) {
	if status != "" {
		return threadSpawn{}, status
	}
	spawn, _, _ := parseCodexSessionSource(source)
	if spawn.ParentThreadID == "" {
		return threadSpawn{}, "root"
	}
	return spawn, "present"
}

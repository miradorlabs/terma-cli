//go:build !windows

package opencode

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func digest(prefix, id string, n int) []byte {
	sum := sha256.Sum256([]byte(prefix + id))
	out := sum[:n]
	if bytes.Count(out, []byte{0}) == n {
		out[n-1] = 1
	}
	return out
}

func ocTraceID(sessionID string) []byte { return digest("terma-opencode:", sessionID, 16) }

func ocSpanID(kind, id string) []byte { return digest("terma-opencode-span:"+kind+":", id, 8) }

func clean(s string) string { return strings.ToValidUTF8(s, "\ufffd") }

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func truncateUTF16(s string, maxUnits int) string {
	s = clean(s)
	units := 0
	for i, r := range s {
		w := 1
		if r > 0xFFFF {
			w = 2
		}
		if units+w > maxUnits {
			return s[:i] + ellipsis
		}
		units += w
	}
	return s
}

func ocIsAuxiliary(c *ocCall) bool {
	return c.kind == "title" || c.kind == "compaction" || c.agent == "title" || c.agent == "compaction"
}

func ocDetectToolSkill(t *ocTool) string {
	if !contexttelemetry.MayCarryToolSkill(t.name) {
		return ""
	}
	if len(t.input) > 0 {
		var raw any
		if json.Unmarshal(t.input, &raw) == nil {
			if sk, ok := contexttelemetry.ExtractToolSkill(t.name, raw); ok {
				return sk
			}
		}
	}
	if contexttelemetry.IsFileReadTool(t.name) {
		for _, f := range t.files {
			if sk := contexttelemetry.ExtractSkillFromPath(f); sk != "" {
				return sk
			}
		}
		for _, f := range t.rawFiles {
			if sk := contexttelemetry.ExtractSkillFromPath(f); sk != "" {
				return sk
			}
		}
	}
	return ""
}

func (e *encoder) initCommon(parentPresent func(string) bool) {
	s := e.s
	e.common.str(semconv.SessionIDKey, s.id)
	e.suppCommon.str(semconv.SessionIDKey, s.id)
	e.common.str("opencode.version", s.version)
	if p := s.parentID; p != "" && p != s.id {
		e.isSubagent = true
		e.common.str(semconv.TermaAgentIDKey, s.id)
		e.common.boolean(semconv.TermaAgentIsSubagentKey, true)
		e.suppCommon.str(semconv.TermaAgentIDKey, s.id)
		e.suppCommon.boolean(semconv.TermaAgentIsSubagentKey, true)
		if session.ValidID(p) && parentPresent != nil && parentPresent(p) {
			e.common.str("opencode.parent_session.id", p)
			e.common.str(semconv.TermaAgentParentIDKey, p)
			e.suppCommon.str(semconv.TermaAgentParentIDKey, p)
		}
	}
	e.common.boolean(semconv.TermaSessionHistoricalKey, true)
	e.suppCommon.boolean(semconv.TermaSessionHistoricalKey, true)
}

func (e *encoder) addScanCount(ev ocEvent) {
	e.count++
	switch ev.kind {
	case evPrompt:
		e.count += len(contexttelemetry.ExtractPromptSkills(ev.prompt.text))
	case evCall:
		if ev.call.kind == "compaction" && ev.call.err == nil {
			e.count++
		}
	case evTool:
		t := ev.tool
		if t.status != "completed" {
			return
		}
		if ocDetectToolSkill(t) != "" {
			e.count++
		}
		if editTool(t.name) && len(t.rawFiles) > 0 {
			e.count++
		}
	}
}

func ocAppendBytesKVs(a *kvs, b contexttelemetry.CategoryBytes) {
	*a = b.AppendOTLP(*a)
}

func ocAppendContextWindowKVs(a *kvs, window, threshold int64) {
	*a = contexttelemetry.AppendContextWindowOTLP(*a, window, threshold)
}

func (e *encoder) updateContextWindow(window, threshold int64) {
	if window > 0 {
		e.contextWindow = window
	}
	if threshold > 0 {
		e.compactionThreshold = threshold
	}
}

func (e *encoder) emitCompaction(c *ocCall) {
	var a kvs
	a.str(semconv.GenAIMainAgentNameKey, name)
	a.boolean(semconv.GenAIConversationCompactedKey, true)
	a.str(semconv.TermaEvidenceSourceKey, "opencode_history")
	a.str(semconv.TermaCompactionItemIDKey, cmp.Or(c.id, c.msgID, "compaction-"+strconv.FormatInt(max(c.startMs, c.endMs), 10)))
	if trig := contexttelemetry.NormalizeCompactionTrigger(c.compactionReason, nil); trig != "" {
		a.str(semconv.TermaCompactionTriggerKey, trig)
	}
	if c.preTokens > 0 {
		a.integer(semconv.TermaCompactionPreTokensKey, c.preTokens)
	}
	if c.postTokens > 0 {
		a.integer(semconv.TermaCompactionPostTokensKey, c.postTokens)
	}
	ocAppendContextWindowKVs(&a, cmp.Or(c.contextWindow, e.contextWindow), cmp.Or(c.compactionThreshold, e.compactionThreshold))
	a.str(semconv.GenAIRequestModelKey, c.model)
	if e.isSubagent {
		a.str(semconv.TermaAgentTypeKey, cmp.Or(c.agent, "subagent"))
		if c.agent != "" {
			a.str(semconv.GenAIAgentNameKey, c.agent)
		}
	}
	if c.startMs > 0 && c.endMs >= c.startMs {
		a.integer(semconv.TermaOperationDurationMsKey, c.endMs-c.startMs)
	}
	e.suppLog(semconv.TermaCompactionEvent, a, nanos(max(c.startMs, c.endMs)))
}

func (e *encoder) emitSkillLoaded(skill, source, turnID, toolCallID, toolName, agent string, atMs int64) {
	var a kvs
	a.str(semconv.GenAIMainAgentNameKey, name)
	a.str(semconv.TermaEvidenceSourceKey, "opencode_history")
	a.str(semconv.TermaSkillNameKey, skill)
	a.str(semconv.TermaSkillSourceKey, source)
	a.str(semconv.TermaSkillTriggerKey, contexttelemetry.DeriveSkillTrigger(source, e.isSubagent))
	a.str(semconv.TermaTurnIDKey, turnID)
	a.str(semconv.GenAIToolCallIDKey, toolCallID)
	a.str(semconv.GenAIToolNameKey, toolName)
	if e.isSubagent {
		a.str(semconv.TermaAgentTypeKey, cmp.Or(agent, "subagent"))
		if agent != "" {
			a.str(semconv.GenAIAgentNameKey, agent)
		}
	}
	e.suppLog(semconv.TermaSkillLoadedEvent, a, nanos(atMs))
}

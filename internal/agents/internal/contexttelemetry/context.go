package contexttelemetry

import (
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func ClaudeContextWindow(model string) int64 {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return 0
	}
	if strings.Contains(m, "[1m]") || strings.HasSuffix(m, "-1m") || strings.HasSuffix(m, ":1m") {
		return 1_000_000
	}
	if strings.Contains(m, "[200k]") || strings.HasSuffix(m, "-200k") || strings.HasSuffix(m, ":200k") {
		return 200_000
	}
	return 0
}

func NormalizeCompactionTrigger(raw string, auto *bool) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto", "automatic", "threshold", "context_limit", "overflow", "auto_compact", "auto-compact":
		return semconv.TermaCompactionTriggerAuto
	case "manual", "user", "command", "slash", "manual_compact", "manual-compact":
		return semconv.TermaCompactionTriggerManual
	}
	if auto != nil {
		if *auto {
			return semconv.TermaCompactionTriggerAuto
		}
		return semconv.TermaCompactionTriggerManual
	}
	return ""
}

func IsAuxiliaryPurpose(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return false
	}
	switch s {
	case "compact", "compaction", "compaction_summary", "conversation-compaction",
		"title", "session_title", "generate_title", "summary", "summarize",
		"prompt_suggestion", "suggestion", "suggestions",
		"side_question", "btw", "reminder", "reminder_child",
		"memory", "memory_consolidation", "memorize", "observer",
		"guardian", "review", "probe_review", "cache_warm", "judgment", "oneshot", "auxiliary":
		return true
	}
	for _, prefix := range []string{"compact", "title", "prompt_suggestion", "side_question", "memory_", "guardian", "reminder"} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

type AgentIdentity struct {
	AgentID       string
	ParentAgentID string
	AgentName     string
	AgentType     string
	AgentPath     string
	IsSubagent    bool
}

func (a AgentIdentity) resolvedType() string {
	if a.AgentType != "" {
		return a.AgentType
	}
	if a.IsSubagent {
		if a.AgentName != "" {
			return a.AgentName
		}
		return "subagent"
	}
	return ""
}

func (a AgentIdentity) AppendOTLP(attrs []*commonpb.KeyValue) []*commonpb.KeyValue {
	if a.AgentID != "" {
		attrs = append(attrs, strKV(semconv.TermaAgentIDKey, a.AgentID))
	}
	if a.ParentAgentID != "" {
		attrs = append(attrs, strKV(semconv.TermaAgentParentIDKey, a.ParentAgentID))
	}
	if t := a.resolvedType(); t != "" {
		attrs = append(attrs, strKV(semconv.TermaAgentTypeKey, t))
	}
	if a.AgentPath != "" {
		attrs = append(attrs, strKV(semconv.TermaAgentPathKey, a.AgentPath))
	}
	if a.IsSubagent {
		attrs = append(attrs, boolKV(semconv.TermaAgentIsSubagentKey, true))
	}
	if a.AgentName != "" {
		attrs = append(attrs, strKV(semconv.GenAIAgentNameKey, a.AgentName))
	}
	return attrs
}

func (a AgentIdentity) ApplyMap(attrs map[string]any) {
	if attrs == nil {
		return
	}
	if a.AgentID != "" {
		attrs[semconv.TermaAgentIDKey] = a.AgentID
	}
	if a.ParentAgentID != "" {
		attrs[semconv.TermaAgentParentIDKey] = a.ParentAgentID
	}
	if t := a.resolvedType(); t != "" {
		attrs[semconv.TermaAgentTypeKey] = t
	}
	if a.AgentPath != "" {
		attrs[semconv.TermaAgentPathKey] = a.AgentPath
	}
	if a.IsSubagent {
		attrs[semconv.TermaAgentIsSubagentKey] = true
	}
	if a.AgentName != "" {
		attrs[semconv.GenAIAgentNameKey] = a.AgentName
	}
}

func AppendContextWindowOTLP(attrs []*commonpb.KeyValue, windowSize, compactionThreshold int64) []*commonpb.KeyValue {
	if windowSize > 0 {
		attrs = append(attrs, intKV(semconv.TermaContextWindowSizeKey, windowSize))
	}
	if compactionThreshold > 0 {
		attrs = append(attrs, intKV(semconv.TermaCompactionThresholdKey, compactionThreshold))
	}
	return attrs
}

func ApplyContextWindowMap(attrs map[string]any, windowSize, compactionThreshold int64) {
	if attrs == nil {
		return
	}
	if windowSize > 0 {
		attrs[semconv.TermaContextWindowSizeKey] = windowSize
	}
	if compactionThreshold > 0 {
		attrs[semconv.TermaCompactionThresholdKey] = compactionThreshold
	}
}

func AppendCallCategoryOTLP(attrs []*commonpb.KeyValue, isAux bool) []*commonpb.KeyValue {
	if isAux {
		return append(attrs, strKV(semconv.TermaModelCallCategoryKey, semconv.TermaModelCallCategoryAuxiliary))
	}
	return attrs
}

func ApplyCallCategoryMap(attrs map[string]any, isAux bool) {
	if isAux && attrs != nil {
		attrs[semconv.TermaModelCallCategoryKey] = semconv.TermaModelCallCategoryAuxiliary
	}
}

func DeriveSkillTrigger(source string, isSubagent bool) string {
	if isSubagent {
		return semconv.TermaSkillTriggerNested
	}
	if source == semconv.TermaSkillSourcePrompt {
		return semconv.TermaSkillTriggerUser
	}
	return semconv.TermaSkillTriggerModel
}

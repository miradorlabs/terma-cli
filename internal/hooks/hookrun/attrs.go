package hookrun

import (
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const maxAttrLen = 1024

func BoundedAttr(attrs map[string]any, key, v string) {
	if v != "" && len(v) <= maxAttrLen {
		attrs[key] = v
	}
}

func EvidenceAttrs(tool, source, hook string) map[string]any {
	return map[string]any{
		semconv.GenAIMainAgentNameKey: tool, semconv.TermaEvidenceSourceKey: source, semconv.TermaHookEventKey: hook,
	}
}

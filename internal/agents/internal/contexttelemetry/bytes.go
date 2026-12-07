package contexttelemetry

import (
	"slices"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type CategoryBytes struct {
	SystemBytes   int64 `json:"system_bytes,omitempty"`
	ToolsBytes    int64 `json:"tools_bytes,omitempty"`
	FilesBytes    int64 `json:"files_bytes,omitempty"`
	SummaryBytes  int64 `json:"summary_bytes,omitempty"`
	MessagesBytes int64 `json:"messages_bytes,omitempty"`
}

func (c CategoryBytes) Any() bool {
	return c.SystemBytes > 0 || c.ToolsBytes > 0 || c.FilesBytes > 0 || c.SummaryBytes > 0 || c.MessagesBytes > 0
}

func (c CategoryBytes) AppendOTLP(attrs []*commonpb.KeyValue) []*commonpb.KeyValue {
	if !c.Any() {
		return attrs
	}
	return append(attrs,
		intKV(semconv.TermaContextBreakdownSystemBytesKey, max(0, c.SystemBytes)),
		intKV(semconv.TermaContextBreakdownToolsBytesKey, max(0, c.ToolsBytes)),
		intKV(semconv.TermaContextBreakdownFilesBytesKey, max(0, c.FilesBytes)),
		intKV(semconv.TermaContextBreakdownSummaryBytesKey, max(0, c.SummaryBytes)),
		intKV(semconv.TermaContextBreakdownMessagesBytesKey, max(0, c.MessagesBytes)),
	)
}

func (c CategoryBytes) ApplyMap(attrs map[string]any) {
	if attrs == nil || !c.Any() {
		return
	}
	attrs[semconv.TermaContextBreakdownSystemBytesKey] = max(0, c.SystemBytes)
	attrs[semconv.TermaContextBreakdownToolsBytesKey] = max(0, c.ToolsBytes)
	attrs[semconv.TermaContextBreakdownFilesBytesKey] = max(0, c.FilesBytes)
	attrs[semconv.TermaContextBreakdownSummaryBytesKey] = max(0, c.SummaryBytes)
	attrs[semconv.TermaContextBreakdownMessagesBytesKey] = max(0, c.MessagesBytes)
}

const maxTrackedAgents = 256

type ByteTracker struct {
	byAgent map[string]*CategoryBytes
	order   []string
}

func (t *ByteTracker) entry(agentID string) *CategoryBytes {
	if t.byAgent == nil {
		t.byAgent = map[string]*CategoryBytes{}
	}
	if c, ok := t.byAgent[agentID]; ok {
		return c
	}
	if len(t.byAgent) >= maxTrackedAgents {
		for len(t.order) > 0 && len(t.byAgent) >= maxTrackedAgents {
			evict := t.order[0]
			copy(t.order, t.order[1:])
			t.order[len(t.order)-1] = ""
			t.order = t.order[:len(t.order)-1]
			if evict == "" {
				continue
			}
			delete(t.byAgent, evict)
		}
	}
	c := &CategoryBytes{}
	t.byAgent[agentID] = c
	if agentID != "" {
		t.order = append(t.order, agentID)
	}
	return c
}

func (t *ByteTracker) Delete(agentID string) {
	if t == nil || t.byAgent == nil || agentID == "" {
		return
	}
	if _, ok := t.byAgent[agentID]; !ok {
		return
	}
	delete(t.byAgent, agentID)
	t.order = slices.DeleteFunc(t.order, func(id string) bool { return id == agentID })
}

func (t *ByteTracker) SetSystem(agentID string, n int64) {
	if n <= 0 {
		return
	}
	t.entry(agentID).SystemBytes = n
}

func (t *ByteTracker) AddSystem(agentID string, n int64) {
	if n <= 0 {
		return
	}
	t.entry(agentID).SystemBytes += n
}

func (t *ByteTracker) AddTools(agentID string, n int64) {
	if n <= 0 {
		return
	}
	t.entry(agentID).ToolsBytes += n
}

func (t *ByteTracker) AddFiles(agentID string, n int64) {
	if n <= 0 {
		return
	}
	t.entry(agentID).FilesBytes += n
}

func (t *ByteTracker) AddSummary(agentID string, n int64) {
	if n <= 0 {
		return
	}
	t.entry(agentID).SummaryBytes += n
}

func (t *ByteTracker) AddMessages(agentID string, n int64) {
	if n <= 0 {
		return
	}
	t.entry(agentID).MessagesBytes += n
}

func (t *ByteTracker) AddToolResult(agentID, toolName string, n int64) {
	if n <= 0 {
		return
	}
	if IsFileReadTool(toolName) {
		t.AddFiles(agentID, n)
		return
	}
	t.AddTools(agentID, n)
}

func (t *ByteTracker) Compact(agentID string, summaryBytes int64) {
	if t == nil {
		return
	}
	if summaryBytes <= 0 {
		if t.byAgent == nil {
			return
		}
		if _, ok := t.byAgent[agentID]; !ok {
			return
		}
	}
	c := t.entry(agentID)
	sys := c.SystemBytes
	*c = CategoryBytes{SystemBytes: sys}
	if summaryBytes > 0 {
		c.SummaryBytes = summaryBytes
	}
}

func (t *ByteTracker) Snapshot(agentID string) CategoryBytes {
	if t == nil || t.byAgent == nil {
		return CategoryBytes{}
	}
	c, ok := t.byAgent[agentID]
	if !ok {
		return CategoryBytes{}
	}
	return *c
}

func IsFileReadTool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "read", "read_file", "readfile", "view", "view_file", "view_file_outline", "view_code_item",
		"get_file_contents", "get_file", "open_file", "read_notebook", "notebookread", "cat":
		return true
	default:
		return false
	}
}

func strKV(key, val string) *commonpb.KeyValue {
	return &commonpb.KeyValue{
		Key:   key,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: val}},
	}
}

func intKV(key string, val int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{
		Key:   key,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: val}},
	}
}

func boolKV(key string, val bool) *commonpb.KeyValue {
	return &commonpb.KeyValue{
		Key:   key,
		Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: val}},
	}
}

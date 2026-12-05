package copilot

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type cpSegment struct {
	inter *cpInteraction
	spans []*tracepb.Span
	logs  []*logspb.LogRecord
}

type cpItem struct {
	seq  int
	call *cpCall
	tool *cpTool
}

type cpEncoder struct {
	r        *cpReplay
	in       *cpInteraction
	traceID  []byte
	invokeID []byte
	children map[string][]cpItem
	visited  map[string]bool
	spans    []*tracepb.Span
	logs     []*logspb.LogRecord
	mainCall int
	callKeys map[string]int
	cost     *float64
	nano     *float64
	provider string
	model    string
}

func cpHash(n int, parts ...string) []byte {
	h := sha256.Sum256([]byte(strings.Join(parts, "")))
	b := append([]byte(nil), h[:n]...)
	if slices.Max(b) == 0 {
		b[n-1] = 1
	}
	return b
}

func toolSpanID(sessionID, key string) []byte {
	return cpHash(8, "terma-copilot-span:tool:", sessionID, ":", key)
}

func nanos(t time.Time) uint64 {
	if t.IsZero() || t.UnixNano() <= 0 {
		return 0
	}
	return uint64(t.UnixNano())
}

func kvStr(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.ToValidUTF8(v, "\uFFFD")}}}
}

func kvInt(k string, v int64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: v}}}
}

func kvBool(k string, v bool) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: v}}}
}

func kvDouble(k string, v float64) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_DoubleValue{DoubleValue: v}}}
}

func kvStrs(k string, vs []string) *commonpb.KeyValue {
	arr := &commonpb.ArrayValue{}
	for _, v := range vs {
		arr.Values = append(arr.Values, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.ToValidUTF8(v, "\uFFFD")}})
	}
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: arr}}}
}

func addStr(attrs []*commonpb.KeyValue, k, v string) []*commonpb.KeyValue {
	if v == "" {
		return attrs
	}
	return append(attrs, kvStr(k, v))
}

func providerName(u *cpUsage, byok string) string {
	if u != nil && u.IsByok != nil {
		if !*u.IsByok {
			return "github"
		}
		if u.ModelProvider != "" && u.ModelProvider != "other" {
			return u.ModelProvider
		}
		return cmp.Or(u.ProviderType, u.ModelProvider, "byok")
	}
	return cmp.Or(byok, "github")
}

func messagesJSON(role, text string) string {
	if text == "" {
		return ""
	}
	b, _ := json.Marshal([]map[string]any{{"role": role, "parts": []map[string]string{{"type": "text", "content": text}}}})
	return string(b)
}

func spanTimes(sp *tracepb.Span, start, end, fallback time.Time) {
	start, end = cmp.Or(start, end, fallback), cmp.Or(end, start, fallback)
	sp.StartTimeUnixNano, sp.EndTimeUnixNano = nanos(start), nanos(end)
	if sp.EndTimeUnixNano < sp.StartTimeUnixNano {
		sp.EndTimeUnixNano = sp.StartTimeUnixNano
	}
}

func (e *cpEncoder) common(op string) []*commonpb.KeyValue {
	return []*commonpb.KeyValue{kvStr("gen_ai.operation.name", op), kvStr("gen_ai.conversation.id", e.r.sessionID), kvBool(semconv.TermaSessionHistoricalKey, true)}
}

func (e *cpEncoder) takePrompt(c *cpCall) *cpPrompt {
	in := e.in
	if c.errType != "" || isCopilotAuxiliaryCall(c) {
		return nil
	}
	if c.group != nil && c.group.originating != "" {
		if i := slices.IndexFunc(in.prompts, func(p *cpPrompt) bool { return !p.consumed && p.messageID == c.group.originating }); i >= 0 {
			for _, p := range in.prompts[:i+1] {
				p.consumed = true
			}
			return in.prompts[i]
		}
	}
	if c.usage != nil && c.usage.Initiator != "user" || c.usage == nil && e.mainCall > 0 {
		return nil
	}
	if i := slices.IndexFunc(in.prompts, func(p *cpPrompt) bool { return !p.consumed }); i >= 0 {
		in.prompts[i].consumed = true
		return in.prompts[i]
	}
	return nil
}

func (e *cpEncoder) callKey(c *cpCall) string {
	key := ""
	if c.group != nil {
		key = c.group.apiCallID
	}
	if c.usage != nil {
		key = cmp.Or(key, c.usage.APICallID, c.serviceRequestID, c.usage.Accounting.UsageID)
	}
	key = cmp.Or(key, c.serviceRequestID, e.in.id+":call:"+strconv.Itoa(c.seq))
	e.callKeys[key]++
	if n := e.callKeys[key]; n > 1 {
		key += ":dup:" + strconv.Itoa(n)
	}
	return key
}

func (e *cpEncoder) chat(c *cpCall, parent []byte, sub bool) {
	key := e.callKey(c)
	sid := e.r.sessionID
	id := cpHash(8, "terma-copilot-span:chat:", sid, ":", key)
	if sub {
		id = cpHash(8, "terma-copilot-span:subchat:", sid, ":", c.scope, ":", key)
	}
	isAux := isCopilotAuxiliaryCall(c)
	provider := providerName(c.usage, c.byok)
	attrs := append(e.common("chat"), kvStr(semconv.GenAIProviderNameKey, provider))
	attrs = addStr(attrs, semconv.GenAIRequestModelKey, c.model)
	attrs = contexttelemetry.AppendContextWindowOTLP(attrs, c.contextWindow, c.compactionThreshold)
	if sub {
		attrs = e.r.scopeIdentity(c.scope).AppendOTLP(attrs)
	}
	initiator := "sub-agent"
	if !sub {
		initiator = "agent"
		if isAux {
			attrs = append(attrs, kvStr("github.copilot.interaction_id", e.in.id))
		} else {
			prompt := e.takePrompt(c)
			attrs = append(attrs, kvStr("github.copilot.interaction_id", e.in.id), kvStr("github.copilot.turn_id", strconv.Itoa(e.mainCall)))
			e.mainCall++
			if prompt != nil {
				initiator = "user"
				attrs = addStr(attrs, "gen_ai.input.messages", messagesJSON("user", prompt.content))
			}
			e.provider, e.model = cmp.Or(e.provider, provider), cmp.Or(e.model, c.model)
		}
	}
	attrs = contexttelemetry.AppendCallCategoryOTLP(attrs, isAux)
	if !isAux {
		attrs = c.bytes.AppendOTLP(attrs)
	}
	attrs = append(attrs, kvStr("github.copilot.initiator", initiator))
	if u := c.usage; u != nil {
		attrs = addStr(attrs, semconv.GenAIResponseModelKey, cmp.Or(u.ResponseModel, c.model))
		attrs = addStr(attrs, semconv.GenAIRequestReasoningLevelKey, u.ReasoningEffort)
		attrs = addStr(attrs, "github.copilot.service_request_id", u.ServiceRequestID)
		if u.FinishReason != "" {
			attrs = append(attrs, kvStrs(semconv.GenAIResponseFinishReasonsKey, []string{u.FinishReason}))
		}
		if u.InputTokens != nil {
			attrs = append(attrs, kvInt(semconv.GenAIUsageInputTokensKey, *u.InputTokens))
		}
		out := u.OutputTokens
		if c.group != nil {
			out = max(out, c.group.output)
		}
		attrs = append(attrs, kvInt(semconv.GenAIUsageOutputTokensKey, out), kvInt(semconv.GenAIUsageCacheReadInputTokensKey, u.CacheReadTokens),
			kvInt("gen_ai.usage.cache_write.input_tokens", u.CacheWriteTokens))
		if u.ReasoningTokens != nil {
			attrs = append(attrs, kvInt(semconv.GenAIUsageReasoningOutputTokensKey, *u.ReasoningTokens))
		}
		if u.TimeToFirstTokenMs != nil && *u.TimeToFirstTokenMs >= 0 {
			attrs = append(attrs, kvDouble("gen_ai.response.time_to_first_chunk", *u.TimeToFirstTokenMs/1000))
		}
		if u.Cost != nil {
			attrs = append(attrs, kvDouble("github.copilot.cost", *u.Cost))
			e.cost = addF(e.cost, *u.Cost, sub)
		}
		if n := u.CopilotUsage.TotalNanoAiu; n != nil {
			attrs = append(attrs, kvDouble("github.copilot.nano_aiu", *n))
			e.nano = addF(e.nano, *n, sub)
		}
	} else if c.group != nil {
		attrs = addStr(attrs, semconv.GenAIResponseModelKey, c.model)
		attrs = append(attrs, kvInt(semconv.GenAIUsageOutputTokensKey, c.group.output))
	}
	if c.group != nil {
		attrs = addStr(attrs, "gen_ai.output.messages", messagesJSON("assistant", c.group.content))
	}
	sp := &tracepb.Span{TraceId: e.traceID, SpanId: id, ParentSpanId: parent, Name: strings.TrimSpace("chat " + c.model), Kind: tracepb.Span_SPAN_KIND_CLIENT}
	if c.errType != "" {
		attrs = append(attrs, kvStr(semconv.ErrorTypeKey, c.errType))
		sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	}
	sp.Attributes = attrs
	spanTimes(sp, c.start, c.end, e.in.start)
	e.spans = append(e.spans, sp)
}

func addF(sum *float64, v float64, sub bool) *float64 {
	if sub {
		return sum
	}
	if sum == nil {
		return &v
	}
	v += *sum
	return &v
}

func (e *cpEncoder) tool(t *cpTool, parent []byte, agentName string) {
	attrs := append(e.common("execute_tool"), kvStr(semconv.GenAIToolNameKey, t.name), kvStr(semconv.GenAIToolCallIDKey, t.id), kvStr(semconv.GenAIToolTypeKey, "function"))
	if t.scope != "" {
		id := e.r.scopeIdentity(t.scope)
		id.AgentName = cmp.Or(agentName, id.AgentName)
		attrs = id.AppendOTLP(attrs)
	} else {
		attrs = addStr(attrs, semconv.GenAIAgentNameKey, agentName)
	}
	if t.skillName != "" {
		attrs = append(attrs, kvStr(semconv.TermaSkillNameKey, t.skillName), kvStr(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool))
	}
	attrs = addStr(attrs, semconv.GenAIToolCallArgumentsKey, t.args)
	attrs = addStr(attrs, semconv.GenAIToolCallResultKey, t.result)
	attrs = addStr(attrs, "github.copilot.tool.parameters.command", t.command)
	attrs = addStr(attrs, "github.copilot.tool.parameters.mcp_server_name", t.mcpServer)
	attrs = addStr(attrs, "github.copilot.tool.parameters.mcp_tool_name", t.mcpTool)
	if t.exit != nil && shellTools[t.name] {
		attrs = append(attrs, kvInt("process.exit.code", *t.exit))
	}
	errType := ""
	switch {
	case t.denied:
		errType = "denied"
	case !t.complete:
		errType = "aborted"
	case !t.success && (t.exit == nil || !shellTools[t.name]):
		errType = cmp.Or(t.errCode, "ToolError")
	}
	sp := &tracepb.Span{TraceId: e.traceID, SpanId: e.r.toolSpans[t], ParentSpanId: parent, Name: "execute_tool " + t.name, Kind: tracepb.Span_SPAN_KIND_INTERNAL}
	if errType != "" {
		attrs = append(attrs, kvStr(semconv.ErrorTypeKey, errType))
		sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	}
	sp.Attributes = attrs
	spanTimes(sp, t.start, t.end, e.in.start)
	e.spans = append(e.spans, sp)
	if paths := t.touched(); len(paths) > 0 {
		at := cmp.Or(t.end, t.start, e.in.start)
		e.logs = append(e.logs, e.r.suppRecord(semconv.TermaFilesTouchedEvent, at,
			kvStr(semconv.GenAIToolNameKey, t.name), kvStr(semconv.GenAIToolCallIDKey, t.id), kvStrs(semconv.TermaFilesPathsKey, paths)))
	}
}

func (e *cpEncoder) scope(scope string, parent []byte, agentName string, depth int) {
	e.visited[scope] = true
	items := e.children[scope]
	slices.SortStableFunc(items, func(a, b cpItem) int { return a.seq - b.seq })
	for _, it := range items {
		if it.call != nil {
			e.chat(it.call, parent, scope != "")
			continue
		}
		t := it.tool
		e.tool(t, parent, agentName)
		key, sub := t.id, e.r.subs[e.r.launchKey[t]]
		if sub != nil {
			key = e.r.launchKey[t]
		} else if e.r.subs[key] != nil {
			continue
		}
		if e.visited[key] || depth >= maxScopeDepth || sub == nil && len(e.children[key]) == 0 {
			continue
		}
		if sub == nil {
			sub = &cpSub{id: key, start: t.start, end: t.end}
		}
		subID := cpHash(8, "terma-copilot-span:subagent:", e.r.sessionID, ":", key)
		name := cmp.Or(sub.agentName, sub.agentType, "task")
		attrs := append(e.common("invoke_agent"), kvStr("github.copilot.agent.type", cmp.Or(sub.agentType, "builtin")))
		id := e.r.scopeIdentity(key)
		id.AgentName = name
		attrs = id.AppendOTLP(attrs)
		sp := &tracepb.Span{TraceId: e.traceID, SpanId: subID, ParentSpanId: e.r.toolSpans[t], Name: "invoke_agent " + name, Kind: tracepb.Span_SPAN_KIND_INTERNAL, Attributes: attrs}
		if sub.failed {
			sp.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
		}
		spanTimes(sp, sub.start, sub.end, t.start)
		e.spans = append(e.spans, sp)
		e.scope(key, subID, name, depth+1)
	}
}

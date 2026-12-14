package copilot

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
)

type cpUsage struct {
	Accounting struct {
		SourceSessionID string `json:"sourceSessionId"`
		Sequence        int64  `json:"sequence"`
		UsageID         string `json:"usageId"`
	} `json:"accounting"`
	Model               string   `json:"model"`
	ResponseModel       string   `json:"responseModel"`
	Initiator           string   `json:"initiator"`
	InteractionType     string   `json:"interactionType"`
	IsByok              *bool    `json:"isByok"`
	ModelProvider       string   `json:"modelProvider"`
	ProviderType        string   `json:"providerType"`
	APICallID           string   `json:"apiCallId"`
	ServiceRequestID    string   `json:"serviceRequestId"`
	FinishReason        string   `json:"finishReason"`
	ReasoningEffort     string   `json:"reasoningEffort"`
	ContextWindow       int64    `json:"contextWindow"`
	MaxContextTokens    int64    `json:"maxContextTokens"`
	CompactionThreshold int64    `json:"compactionThreshold"`
	InputTokens         *int64   `json:"inputTokens"`
	OutputTokens        int64    `json:"outputTokens"`
	CacheReadTokens     int64    `json:"cacheReadTokens"`
	CacheWriteTokens    int64    `json:"cacheWriteTokens"`
	ReasoningTokens     *int64   `json:"reasoningTokens"`
	Duration            float64  `json:"duration"`
	TimeToFirstTokenMs  *float64 `json:"timeToFirstTokenMs"`
	Cost                *float64 `json:"cost"`
	CopilotUsage        struct {
		TotalNanoAiu *float64 `json:"totalNanoAiu"`
	} `json:"copilotUsage"`
}

type cpUsageRec struct {
	usage               cpUsage
	key                 string
	scope               string
	inter               *cpInteraction
	seq                 int
	turn                int
	at                  time.Time
	byok                string
	contextWindow       int64
	compactionThreshold int64
	bytes               contexttelemetry.CategoryBytes
	group               *cpGroup
}

type cpGroup struct {
	scope               string
	inter               *cpInteraction
	apiCallID           string
	originating         string
	model               string
	content             string
	output              int64
	seq                 int
	turn                int
	at                  time.Time
	byok                string
	contextWindow       int64
	compactionThreshold int64
	bytes               contexttelemetry.CategoryBytes
	usage               *cpUsageRec
}

type cpCall struct {
	seq                 int
	scope               string
	inter               *cpInteraction
	usage               *cpUsage
	group               *cpGroup
	start, end          time.Time
	model               string
	byok                string
	contextWindow       int64
	compactionThreshold int64
	bytes               contexttelemetry.CategoryBytes
	errType             string
	serviceRequestID    string
}

type cpToolRequest struct {
	ToolCallID string          `json:"toolCallId"`
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
}

func (r *cpReplay) assistant(ev cpEnvelope) {
	var d struct {
		InteractionID        string          `json:"interactionId"`
		OriginatingMessageID string          `json:"originatingMessageId"`
		Model                string          `json:"model"`
		Content              string          `json:"content"`
		APICallID            string          `json:"apiCallId"`
		OutputTokens         int64           `json:"outputTokens"`
		ToolRequests         []cpToolRequest `json:"toolRequests"`
		AgentID              string          `json:"agentId"`
		ParentToolCallID     string          `json:"parentToolCallId"`
	}
	if !r.decodeCp(ev.Data, &d) {
		return
	}
	scope := r.scopeOf(ev, d.AgentID, d.ParentToolCallID)
	in := r.rootOfScope(scope)
	if scope == "" {
		in = r.interactionFor(d.InteractionID, d.OriginatingMessageID)
	}
	in.end = later(in.end, r.now)
	r.bytes.AddMessages(scope, int64(len(d.Content)))
	for _, tr := range d.ToolRequests {
		r.bytes.AddTools(scope, rawJSONBytes(tr.Arguments))
		if tr.ToolCallID == "" {
			continue
		}
		t := r.toolFor(tr.ToolCallID, ev, scope, in)
		if t.name == "" {
			t.setArgs(tr.Name, tr.Arguments)
		}
	}
	if d.Model == "" && d.APICallID == "" && d.OutputTokens == 0 && d.Content == "" {
		return
	}
	if r.scanOnly {
		d.Content = ""
	}
	snap := r.bytes.Snapshot(scope)
	if lg := r.lastGroup[scope]; lg != nil && d.APICallID != "" && lg.apiCallID == d.APICallID && lg.inter == in {
		lg.content = capUTF8(lg.content+d.Content, maxMessageBytes)
		lg.output = max(lg.output, d.OutputTokens)
		lg.model = cmp.Or(lg.model, d.Model)
		lg.at = r.now
		lg.bytes = snap
		return
	}
	g := &cpGroup{scope: scope, inter: in, apiCallID: d.APICallID, originating: d.OriginatingMessageID, model: cmp.Or(d.Model, r.model),
		content: capUTF8(d.Content, maxMessageBytes), output: d.OutputTokens, seq: r.seq, turn: r.openSeq, at: r.now, byok: r.byokProvider,
		contextWindow: r.contextWindow, compactionThreshold: r.compactionThreshold, bytes: snap}
	r.groups = append(r.groups, g)
	r.lastGroup[scope] = g
}

func (r *cpReplay) usage(ev cpEnvelope) {
	var d struct {
		Usage                cpUsage `json:"usage"`
		APICallIDFromUsageID bool    `json:"apiCallIdFromUsageId"`
		AgentID              string  `json:"agentId"`
	}
	if !r.decodeCp(ev.Data, &d) {
		return
	}
	u := d.Usage
	acc := u.Accounting
	if acc.Sequence > 0 || acc.UsageID != "" {
		id := acc.SourceSessionID + "\x00" + strconv.FormatInt(acc.Sequence, 10) + "\x00" + acc.UsageID
		if r.usageSeen[id] {
			return
		}
		r.usageSeen[id] = true
	}
	scope := r.scopeOf(ev, d.AgentID, "")
	sub := scope != "" || u.Initiator == "sub-agent" || u.InteractionType == "conversation-subagent"
	if !sub && acc.SourceSessionID != "" && acc.SourceSessionID != r.sessionID {
		return
	}
	if sub && scope == "" {
		scope = "agent:"
	}
	aux := contexttelemetry.IsAuxiliaryPurpose(u.InteractionType) || contexttelemetry.IsAuxiliaryPurpose(u.Initiator)
	win := cmp.Or(u.ContextWindow, u.MaxContextTokens)
	thresh := u.CompactionThreshold
	if !sub && !aux {
		r.updateContextWindow(win, thresh)
		win = cmp.Or(win, r.contextWindow)
		thresh = cmp.Or(thresh, r.compactionThreshold)
	}
	delete(r.lastGroup, scope)
	key := u.APICallID
	if key == "" && d.APICallIDFromUsageID {
		key = acc.UsageID
	}
	rec := &cpUsageRec{usage: u, key: key, scope: scope, inter: r.rootOfScope(scope), seq: r.seq, turn: r.openSeq, at: r.now, byok: r.byokProvider,
		contextWindow:       win,
		compactionThreshold: thresh,
		bytes:               r.bytes.Snapshot(scope)}
	r.usages = append(r.usages, rec)
}

func (r *cpReplay) pairCalls() []*cpCall {
	byKey := map[string][]*cpGroup{}
	for _, g := range r.groups {
		if g.apiCallID != "" {
			k := g.scope + "\x00" + g.apiCallID
			byKey[k] = append(byKey[k], g)
		}
	}
	link := func(u *cpUsageRec, g *cpGroup) {
		u.group, g.usage = g, u
		if g.inter != nil {
			u.inter = g.inter
		}
	}
	for _, u := range r.usages {
		if u.key == "" {
			continue
		}
		if i := slices.IndexFunc(byKey[u.scope+"\x00"+u.key], func(g *cpGroup) bool {
			return g.usage == nil && g.seq > u.seq && (g.inter == u.inter || g.turn == u.turn)
		}); i >= 0 {
			link(u, byKey[u.scope+"\x00"+u.key][i])
		}
	}
	for _, u := range r.usages {
		if u.group != nil {
			continue
		}
		if i := slices.IndexFunc(r.groups, func(g *cpGroup) bool {
			return g.usage == nil && g.scope == u.scope && g.seq > u.seq && g.inter == u.inter && (g.apiCallID == "" || u.key == "")
		}); i >= 0 {
			link(u, r.groups[i])
		}
	}
	calls := make([]*cpCall, 0, len(r.usages)+len(r.groups)+len(r.errCalls))
	for _, u := range r.usages {
		c := &cpCall{seq: u.seq, scope: u.scope, inter: u.inter, usage: &u.usage, group: u.group, end: u.at, model: cmp.Or(u.usage.Model, r.model),
			byok: u.byok, contextWindow: u.contextWindow, compactionThreshold: u.compactionThreshold, bytes: u.bytes, serviceRequestID: u.usage.ServiceRequestID}
		if g := u.group; g != nil {
			c.seq, c.end, c.model = min(g.seq, u.seq), later(u.at, g.at), cmp.Or(u.usage.Model, g.model)
			c.contextWindow = cmp.Or(c.contextWindow, g.contextWindow)
			c.compactionThreshold = cmp.Or(c.compactionThreshold, g.compactionThreshold)
			if !c.bytes.Any() {
				c.bytes = g.bytes
			}
		}
		c.start = c.end
		if d := u.usage.Duration; d > 0 && d < 1e9 {
			c.start = c.end.Add(-time.Duration(d * float64(time.Millisecond)))
		}
		calls = append(calls, c)
	}
	for _, g := range r.groups {
		if g.usage == nil {
			calls = append(calls, &cpCall{seq: g.seq, scope: g.scope, inter: g.inter, group: g, start: g.at, end: g.at, model: g.model, byok: g.byok,
				contextWindow: g.contextWindow, compactionThreshold: g.compactionThreshold, bytes: g.bytes})
		}
	}
	calls = append(calls, r.errCalls...)
	slices.SortStableFunc(calls, func(a, b *cpCall) int { return a.seq - b.seq })
	return calls
}

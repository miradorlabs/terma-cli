package copilot

import (
	"cmp"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
)

type cpEnvelope struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	Timestamp  string          `json:"timestamp"`
	OccurredAt string          `json:"occurredAt"`
	AgentID    string          `json:"agentId"`
	Checkpoint bool            `json:"checkpoint"`
	Data       json.RawMessage `json:"data"`
}

type cpContext struct {
	Cwd               string `json:"cwd"`
	GitRoot           string `json:"gitRoot"`
	Repository        string `json:"repository"`
	HostType          string `json:"hostType"`
	RepositoryHost    string `json:"repositoryHost"`
	Branch            string `json:"branch"`
	PendingGitContext bool   `json:"pendingGitContext"`
}

type cpUserMessage struct {
	Content                 string `json:"content"`
	MessageID               string `json:"messageId"`
	InteractionID           string `json:"interactionId"`
	TurnID                  string `json:"turnId"`
	Delivery                string `json:"delivery"`
	Source                  string `json:"source"`
	AgentAuthored           bool   `json:"agentAuthored"`
	IsAutopilotContinuation bool   `json:"isAutopilotContinuation"`
	AgentID                 string `json:"agentId"`
	ParentToolCallID        string `json:"parentToolCallId"`
}

type ctxState struct {
	cwd, gitRoot, repo, hostType, repoHost, branch string
	pending, outsideGit                            bool
}

type cpPrompt struct {
	messageID, content, source, turnID string
	consumed                           bool
}

type cpInteraction struct {
	id         string
	seq        int
	ctx        ctxState
	prompts    []*cpPrompt
	start, end time.Time
}

type cpReplay struct {
	onLoss              func()
	sessionID           string
	scanOnly            bool
	ws                  copilotWorkspace
	seq                 int
	now                 time.Time
	version             string
	producer            string
	model               string
	contextWindow       int64
	compactionThreshold int64
	bytes               contexttelemetry.ByteTracker
	compactionStarts    map[string]time.Time
	compactions         []cpCompaction
	skillLoads          []cpSkillLoad
	skillToolCalls      map[string]bool
	startSession        string
	detached            string
	ctx                 ctxState
	ctxSeen             bool
	pendingInters       []*cpInteraction
	cwds                map[string]bool
	repos               map[string]bool
	inters              []*cpInteraction
	byInter             map[string]*cpInteraction
	promptOwner         map[string]*cpInteraction
	open                *cpInteraction
	openSeq             int
	forkMsg             string
	byokProvider        string
	agentToSub          map[string]string
	subKey              map[string]string
	subs                map[string]*cpSub
	toolOrder           []*cpTool
	usages              []*cpUsageRec
	usageSeen           map[string]bool
	groups              []*cpGroup
	lastGroup           map[string]*cpGroup
	errCalls            []*cpCall
	toolSpans           map[*cpTool][]byte
	launchKey           map[*cpTool]string
	keys                map[string]int
}

func newCpReplay(sessionID string, ws copilotWorkspace) *cpReplay {
	r := &cpReplay{sessionID: sessionID, ws: ws, cwds: map[string]bool{}, repos: map[string]bool{}}
	r.resetTurns()
	if c := cleanCwd(ws.Cwd); c != "" {
		r.cwds[c] = true
	}
	return r
}

func (r *cpReplay) resetTurns() {
	r.inters, r.open, r.pendingInters, r.toolOrder, r.usages, r.groups, r.errCalls = nil, nil, nil, nil, nil, nil, nil
	r.byInter, r.promptOwner, r.openSeq = map[string]*cpInteraction{}, map[string]*cpInteraction{}, 0
	r.agentToSub, r.subs, r.subKey = map[string]string{}, map[string]*cpSub{}, map[string]string{}
	r.usageSeen, r.lastGroup = map[string]bool{}, map[string]*cpGroup{}
	r.bytes = contexttelemetry.ByteTracker{}
	r.compactionStarts, r.compactions, r.skillLoads, r.skillToolCalls = nil, nil, nil, nil
}

func (r *cpReplay) decodeCp(raw json.RawMessage, v any) bool {
	if len(raw) == 0 {
		if r.onLoss != nil {
			r.onLoss()
		}
		return false
	}
	err := json.Unmarshal(raw, v)
	if r.onLoss != nil && (err != nil || string(raw) == "null") {
		r.onLoss()
	}
	if _, typed := errors.AsType[*json.UnmarshalTypeError](err); typed {
		return true
	}
	return err == nil
}

func cleanCwd(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	return filepath.Clean(cwd)
}

func parseCopilotTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			if t.Year() > 2200 || t.UnixNano() <= 1 {
				return time.Time{}
			}
			return t.UTC()
		}
	}
	return time.Time{}
}

func (r *cpReplay) line(b []byte) {
	var ev cpEnvelope
	if !r.decodeCp(b, &ev) || ev.Checkpoint || ev.Type == "" {
		return
	}
	r.seq++
	if t := parseCopilotTime(cmp.Or(ev.OccurredAt, ev.Timestamp)); !t.IsZero() {
		r.now = t
	}
	switch ev.Type {
	case "session.start":
		var d struct {
			SessionID           string    `json:"sessionId"`
			CopilotVersion      string    `json:"copilotVersion"`
			Producer            string    `json:"producer"`
			SelectedModel       string    `json:"selectedModel"`
			ContextWindow       int64     `json:"contextWindow"`
			MaxContextTokens    int64     `json:"maxContextTokens"`
			CompactionThreshold int64     `json:"compactionThreshold"`
			Detached            string    `json:"detachedFromSpawningParentSessionId"`
			Context             cpContext `json:"context"`
		}
		if !r.decodeCp(ev.Data, &d) {
			return
		}
		r.startSession = cmp.Or(r.startSession, d.SessionID)
		r.detached = cmp.Or(r.detached, d.Detached)
		r.version, r.producer = cmp.Or(d.CopilotVersion, r.version), cmp.Or(d.Producer, r.producer)
		r.model = cmp.Or(d.SelectedModel, r.model)
		r.updateContextWindow(cmp.Or(d.ContextWindow, d.MaxContextTokens), d.CompactionThreshold)
		d.Context.Cwd = cmp.Or(d.Context.Cwd, r.ws.Cwd)
		r.context(d.Context, !hasGit(d.Context))
	case "session.resume":
		var d struct {
			SelectedModel       string    `json:"selectedModel"`
			ContextWindow       int64     `json:"contextWindow"`
			MaxContextTokens    int64     `json:"maxContextTokens"`
			CompactionThreshold int64     `json:"compactionThreshold"`
			Context             cpContext `json:"context"`
		}
		if r.decodeCp(ev.Data, &d) {
			r.model = cmp.Or(d.SelectedModel, r.model)
			r.updateContextWindow(cmp.Or(d.ContextWindow, d.MaxContextTokens), d.CompactionThreshold)
			r.context(d.Context, false)
		}
	case "session.context_changed":
		var d cpContext
		if r.decodeCp(ev.Data, &d) {
			r.context(d, d.PendingGitContext)
		}
	case "session.model_change":
		var d struct {
			NewModel            string `json:"newModel"`
			ContextWindow       int64  `json:"contextWindow"`
			MaxContextTokens    int64  `json:"maxContextTokens"`
			CompactionThreshold int64  `json:"compactionThreshold"`
		}
		if r.decodeCp(ev.Data, &d) && ev.AgentID == "" {
			r.model = cmp.Or(d.NewModel, r.model)
			r.updateContextWindow(cmp.Or(d.ContextWindow, d.MaxContextTokens), d.CompactionThreshold)
		}
	case "session.compaction_start":
		r.compactionStart(ev)
	case "session.compaction_complete", "session.truncation":
		r.compactionComplete(ev)
	case "skill.invoked":
		r.skillInvoked(ev)
	case "session.tool_baseline":
		var d struct {
			Surface string `json:"surface"`
		}
		if r.decodeCp(ev.Data, &d) && ev.AgentID == "" {
			r.byokProvider = byokSurface(d.Surface)
		}
	case "session.info":
		var d struct {
			InfoType string `json:"infoType"`
			Message  string `json:"message"`
		}
		if r.decodeCp(ev.Data, &d) && d.InfoType == "fork" && strings.HasPrefix(d.Message, "Forked from ") {
			r.forkMsg = d.Message
			r.resetTurns()
		}
	case "user.message":
		var d cpUserMessage
		if r.decodeCp(ev.Data, &d) {
			r.userMessage(ev, d)
		}
	case "assistant.turn_start":
		var d struct {
			InteractionID    string `json:"interactionId"`
			ParentToolCallID string `json:"parentToolCallId"`
			AgentID          string `json:"agentId"`
		}
		if !r.decodeCp(ev.Data, &d) {
			return
		}
		if agent := cmp.Or(ev.AgentID, d.AgentID); agent != "" {
			if _, known := r.agentToSub[agent]; !known && d.ParentToolCallID != "" {
				r.agentToSub[agent] = cmp.Or(r.subKey[d.ParentToolCallID], d.ParentToolCallID)
			}
			delete(r.lastGroup, r.scopeOf(ev, d.AgentID, d.ParentToolCallID))
			return
		}
		if d.ParentToolCallID != "" {
			delete(r.lastGroup, cmp.Or(r.subKey[d.ParentToolCallID], d.ParentToolCallID))
			return
		}
		delete(r.lastGroup, "")
		if d.InteractionID != "" {
			if in := r.byInter[d.InteractionID]; in != nil {
				r.setOpen(in)
			} else {
				r.newInteraction(d.InteractionID)
			}
		}
	case "assistant.message":
		r.assistant(ev)
	case "session.usage_record":
		r.usage(ev)
	case "session.error":
		r.sessionError(ev)
	case "tool.execution_start", "tool.execution_complete", "permission.completed":
		r.tool(ev)
	case "subagent.started", "subagent.completed", "subagent.failed":
		r.subagent(ev)
	}
}

func hasGit(c cpContext) bool {
	return c.GitRoot != "" || c.Repository != "" || c.RepositoryHost != "" || c.HostType != ""
}

func byokSurface(surface string) string {
	parts := strings.Split(surface, ":")
	if len(parts) >= 2 && parts[1] == "byok" && parts[0] != "" {
		return parts[0]
	}
	return ""
}

func (r *cpReplay) context(c cpContext, pending bool) {
	cwd := cleanCwd(c.Cwd)
	if cwd == "" {
		return
	}
	r.cwds[cwd] = true
	if !r.ctxSeen || cwd != r.ctx.cwd {
		r.ctxSeen = true
		r.pendingInters = nil
		r.ctx = ctxState{cwd: cwd, pending: true}
	}
	if pending {
		r.ctx.pending = true
		return
	}
	r.ctx = ctxState{cwd: cwd, gitRoot: c.GitRoot, repo: c.Repository, hostType: c.HostType, repoHost: c.RepositoryHost, branch: c.Branch}
	r.ctx.outsideGit = c.GitRoot == "" && c.Repository == "" && c.RepositoryHost == ""
	switch {
	case r.ctx.outsideGit:
		r.repos["outside"] = true
	case c.Repository == "" && c.RepositoryHost == "":
		r.repos["git:"+cleanCwd(c.GitRoot)] = true
	default:
		r.repos["repo:"+strings.ToLower(c.RepositoryHost+"/"+c.Repository)] = true
	}
	for _, in := range r.pendingInters {
		in.ctx = r.ctx
	}
	r.pendingInters = nil
}

func (r *cpReplay) newInteraction(id string) *cpInteraction {
	if id == "" || r.byInter[id] != nil {
		id = "turn-" + strconv.Itoa(r.seq)
	}
	in := &cpInteraction{id: id, seq: r.seq, ctx: r.ctx, start: r.now, end: r.now}
	if in.ctx.cwd == "" {
		in.ctx.cwd = cleanCwd(r.ws.Cwd)
	}
	if r.ctx.pending {
		r.pendingInters = append(r.pendingInters, in)
	}
	r.inters = append(r.inters, in)
	r.byInter[id] = in
	r.setOpen(in)
	return in
}

func (r *cpReplay) setOpen(in *cpInteraction) {
	r.open, r.openSeq = in, r.seq
}

func (r *cpReplay) openInteraction() *cpInteraction {
	if r.open == nil {
		return r.newInteraction("")
	}
	return r.open
}

func isHumanSource(src string) bool {
	return src == "" || src == "user" || strings.HasPrefix(src, "command-") || strings.HasPrefix(src, "schedule-") || strings.HasPrefix(src, "autopilot-")
}

func (r *cpReplay) userMessage(ev cpEnvelope, d cpUserMessage) {
	if scope := r.scopeOf(ev, d.AgentID, d.ParentToolCallID); scope != "" {
		r.recordUserMessageContext(r.rootOfScope(scope), scope, d)
		return
	}
	var in *cpInteraction
	switch {
	case d.Delivery == "steering" || r.open != nil && d.InteractionID != "" && d.InteractionID == r.open.id:
		in = r.openInteraction()
	case d.InteractionID != "" && r.byInter[d.InteractionID] != nil:
		in = r.byInter[d.InteractionID]
		r.setOpen(in)
	default:
		in = r.newInteraction(cmp.Or(d.InteractionID, ev.ID))
	}
	in.end = later(in.end, r.now)
	r.recordUserMessageContext(in, "", d)
	if d.AgentAuthored || d.IsAutopilotContinuation || !isHumanSource(d.Source) {
		return
	}
	p := &cpPrompt{messageID: d.MessageID, source: d.Source, turnID: d.TurnID}
	if !r.scanOnly {
		p.content = capUTF8(d.Content, maxMessageBytes)
	}
	in.prompts = append(in.prompts, p)
	if d.MessageID != "" {
		r.promptOwner[d.MessageID] = in
	}
}

func (r *cpReplay) interactionFor(interactionID, originating string) *cpInteraction {
	if in := r.byInter[interactionID]; interactionID != "" && in != nil {
		return in
	}
	if in := r.promptOwner[originating]; originating != "" && in != nil {
		return in
	}
	return r.openInteraction()
}

func (r *cpReplay) scopeOf(ev cpEnvelope, dataAgent, parentTool string) string {
	agent := cmp.Or(ev.AgentID, dataAgent)
	if agent != "" {
		if s, ok := r.agentToSub[agent]; ok {
			return s
		}
	}
	if parentTool != "" {
		return cmp.Or(r.subKey[parentTool], parentTool)
	}
	if agent != "" {
		return "agent:" + agent
	}
	return ""
}

func (r *cpReplay) sessionError(ev cpEnvelope) {
	var d struct {
		ErrorCode        string `json:"errorCode"`
		ErrorType        string `json:"errorType"`
		ProviderCallID   string `json:"providerCallId"`
		ServiceRequestID string `json:"serviceRequestId"`
		StatusCode       int64  `json:"statusCode"`
	}
	if !r.decodeCp(ev.Data, &d) {
		return
	}
	if d.ErrorCode == "no_account" || d.ErrorCode == "ai_credit_soft_cap_exhausted" || d.ErrorType == "no_account" {
		return
	}
	if d.ProviderCallID == "" && d.ServiceRequestID == "" && d.StatusCode <= 0 {
		return
	}
	scope := r.scopeOf(ev, "", "")
	c := &cpCall{seq: r.seq, scope: scope, end: r.now, start: r.now, model: r.model, byok: r.byokProvider,
		errType: cmp.Or(d.ErrorType, d.ErrorCode, "error"), serviceRequestID: d.ServiceRequestID}
	if scope == "" {
		c.inter = r.openInteraction()
	} else {
		c.inter = r.rootOfScope(scope)
	}
	r.errCalls = append(r.errCalls, c)
}

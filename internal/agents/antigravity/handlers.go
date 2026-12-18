package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const sourceAntigravityHook = "antigravity_hook"

var (
	antigravityObservationDir = hookrun.AgentStateDir(Agent{}.Name(), "observations")
	antigravityTurnDir        = hookrun.AgentStateDir(Agent{}.Name(), "turns")
)

type antigravityHookInput struct {
	ConversationID string          `json:"conversationId"`
	WorkspacePaths []string        `json:"workspacePaths"`
	Cwd            string          `json:"cwd"`
	ModelName      string          `json:"modelName"`
	LastUserInput  string          `json:"lastUserInput"`
	TranscriptPath string          `json:"transcriptPath"`
	Error          string          `json:"error"`
	StepIdx        json.RawMessage `json:"stepIdx"`
	ToolCall       *struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	} `json:"toolCall"`
	InvocationNum      json.RawMessage `json:"invocationNum"`
	InitialNumSteps    json.RawMessage `json:"initialNumSteps"`
	ExecutionNum       json.RawMessage `json:"executionNum"`
	TerminationReason  string          `json:"terminationReason"`
	FullyIdle          *bool           `json:"fullyIdle"`
	ContinuationActive *bool           `json:"continuationActive"`
}

const antigravityTool = "antigravity"

const antigravityConversationEnv = "ANTIGRAVITY_CONVERSATION_ID"

func (in *antigravityHookInput) id() string {
	return cmp.Or(in.ConversationID, os.Getenv(antigravityConversationEnv))
}

func (in *antigravityHookInput) cwd(fallback string) string {
	if in.Cwd != "" {
		return in.Cwd
	}
	if len(in.WorkspacePaths) > 0 && in.WorkspacePaths[0] != "" {
		return in.WorkspacePaths[0]
	}
	return fallback
}

func readAntigravityInput(r io.Reader) (*antigravityHookInput, error) {
	in, err := hookrun.ReadInput[antigravityHookInput](r)
	if err != nil {
		return nil, err
	}
	if !session.ValidID(in.id()) {
		return nil, errors.New("hook input has no safe conversationId")
	}
	return in, nil
}

func antigravityInput(env hookrun.Env) (*antigravityHookInput, bool) {
	in, err := readAntigravityInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		endAntigravityTurnInEnvironment(env)
		return nil, false
	}
	return in, true
}

func antigravityAck(env hookrun.Env) {
	if env.Stdout != nil {
		_, _ = io.WriteString(env.Stdout, "{}\n")
	}
}

func preInvocation(ctx context.Context, env hookrun.Env) error {
	inject, coached, turn := "", "", ""
	var s coach.Session
	defer func() {
		if antigravityRespond(env, coach.Join(coached, inject)) {
			env.EmitNudges(ctx, antigravityTool, s.ID, "PreInvocation", turn, s.Nudges())
		}
	}()
	in, ok := antigravityInput(env)
	if !ok {
		return nil
	}
	env.Cwd = in.cwd(env.Cwd)
	_, acp := antigravityTrajectoryAppData(in)
	invocation, _, invocationKnown := hookrun.JSONNumber(in.InvocationNum, true)
	steps, _, stepsKnown := hookrun.JSONNumber(in.InitialNumSteps, true)
	first := (!invocationKnown || invocation == 0) && (!stepsKnown || steps <= 1)
	if !acp && invocationKnown && invocation == 0 {
		inject = antigravityCommand(env, in.LastUserInput)
		if inject != "" {
			recordAntigravityCommand(env, in)
		}
	}
	if inject == "" {
		coached, s = coachInvocation(env, in, !acp && invocationKnown && invocation == 0)
	}
	r, err := env.Repo(ctx)
	if err != nil {
		env.Logf("not in a git repository: %v", err)
		antigravitySkipCalls(env, in)
		return nil
	}
	if !acp && invocationKnown && invocation == 0 && inject == "" {
		inject = antigravityNotifications(ctx, env, in.id())
	}
	if !acp && invocationKnown && invocation != 0 {
		if coached != "" {
			turn = antigravityTurnID(env, r, in.id())
		}
		return nil
	}
	id := in.id()
	conv := openAntigravityConversation(ctx, env, r, in)
	defer conv.close()
	version := lazyAntigravityVersion(ctx, env)
	conv.version = version
	if acp {
		if conv.state.PendingPre != nil {
			conv.flushPendingPre(ctx, conv.state.PendingPre.TurnID, time.Time{}, false)
		}
		first = invocationKnown && invocation == 1 && (!stepsKnown || steps == 0) && (!conv.held || conv.began)
	}
	turn = beginAntigravityTurnAfter(env, r, in, conv.state.Step)
	model := conv.modelFor(ctx, -1, in.ModelName)
	sess := env.NewSession(r, id, antigravityTool, model)
	now := sess.UpdatedAt
	if active, _ := r.Store.Active(now, 0); active != nil && active.ID == id && !active.StartedAt.IsZero() {
		sess.StartedAt = active.StartedAt
	}
	env.SetActive(r, sess)
	if first {
		env.PruneManifests(r, now)
		conv.at(env).EmitStart(r, sess, withAgentVersion(map[string]any{}, version))
	}
	read := conv.read(ctx)
	if model = conv.modelFor(ctx, -1, in.ModelName); model != "" && model != sess.Model {
		sess.Model = model
		env.SetActive(r, sess)
	}
	if conv.turn != "" {
		turn = conv.turn
	}
	if acp && conv.held && !conv.sawPrompt {
		conv.state.PendingPre = &antigravityPendingPre{
			TurnID:          turn,
			ModelName:       in.ModelName,
			InvocationNum:   in.InvocationNum,
			InitialNumSteps: in.InitialNumSteps,
			ExecutionNum:    in.ExecutionNum,
		}
	} else {
		obsIn := *in
		obsIn.ModelName = model
		conv.at(env).CaptureObservation(ctx, r, hookrun.Observation{
			Tool: antigravityTool, Source: sourceAntigravityHook, StateDir: antigravityObservationDir,
			SessionID: id, Hook: "PreInvocation", TurnID: turn, Attrs: antigravityObservationAttrs(&obsIn, "PreInvocation", turn, read, version),
		})
	}
	conv.spoolTitle(ctx)
	return nil
}

var antigravityEditTools = map[string]bool{
	"write_to_file": true, "replace_file_content": true, "multi_replace_file_content": true,
	"write_file": true, "create_file": true, "edit_file": true, "delete_file": true,
	"str_replace_editor": true, "notebook_edit": true,
}

var antigravityPathKeys = []string{"TargetFile", "Path", "target_file", "file_path", "path", "notebook_path"}

func antigravityEditedPaths(in *antigravityHookInput) []string {
	if in.ToolCall == nil {
		return nil
	}
	return antigravityCallEditedPaths(in.ToolCall.Name, in.ToolCall.Args)
}

func antigravityCallEditedPaths(name string, raw json.RawMessage) []string {
	if !antigravityEditTools[name] || len(raw) == 0 {
		return nil
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return nil
	}
	if name == "str_replace_editor" {
		var command string
		if json.Unmarshal(args["command"], &command) == nil && command == "view" {
			return nil
		}
	}
	var out []string
	for _, key := range antigravityPathKeys {
		var p string
		if json.Unmarshal(args[key], &p) == nil && p != "" {
			out = append(out, p)
		}
	}
	return out
}

func postToolUse(ctx context.Context, env hookrun.Env) error {
	defer antigravityAck(env)
	in, ok := antigravityInput(env)
	if !ok {
		return nil
	}
	coachObserve(env, in)
	env.Cwd = in.cwd(env.Cwd)
	id := in.id()
	sess := session.Session{ID: id, Tool: antigravityTool, Model: in.ModelName}
	files := antigravityEditedPaths(in)
	r, err := env.Repo(ctx)
	if err != nil {
		antigravitySkipCalls(env, in)
		return nil
	}
	conv := openAntigravityConversation(ctx, env, r, in)
	defer conv.close()
	version := lazyAntigravityVersion(ctx, env)
	conv.version = version
	refused := in.ToolCall != nil && conv.refuses(in.ToolCall.Name, in.ToolCall.Args)
	turn := antigravityTurnID(env, r, id)
	_, acp := antigravityTrajectoryAppData(in)
	var call map[string]any
	called := false
	if !acp || in.ToolCall != nil {
		call, called = antigravityToolCallAttrs(in, turn, version)
	}
	if step, stepped := call[semconv.TermaStepIndexKey].(int64); stepped {
		conv.call.step = step
		if acp && in.ToolCall != nil {
			if slices.Contains(conv.state.EmittedToolSteps, step) {
				called = false
				files = nil
			} else {
				conv.markToolStep(step)
			}
		}
	}
	conv.read(ctx)
	model := conv.modelFor(ctx, conv.call.step, in.ModelName)
	sess.Model = model
	if conv.turn != "" && conv.turn != turn {
		turn = conv.turn
		if called {
			call[semconv.TermaTurnIDKey] = turn
		}
	}
	if called {
		hookrun.BoundedAttr(call, semconv.GenAIRequestModelKey, model)
		skillName := ""
		if in.Error == "" && !refused && in.ToolCall != nil && conv.contentFor().tools {
			if sk, ok := contexttelemetry.ExtractToolSkill(in.ToolCall.Name, in.ToolCall.Args); ok {
				skillName = sk
				call[semconv.TermaSkillNameKey] = sk
				call[semconv.TermaSkillSourceKey] = semconv.TermaSkillSourceTool
			}
		}
		if turn != "" && conv.held && !refused && in.ToolCall != nil && conv.contentFor().tools {
			if args, ok := cutArguments(in.ToolCall.Args); ok {
				call[semconv.GenAIToolCallArgumentsKey] = args
			}
		}
		callAt := conv.callTime()
		env.EmitFor(r, spool.Event{Name: semconv.TermaToolCallEvent, SessionID: id, Time: callAt, Attrs: call})
		if skillName != "" {
			callID, _ := call[semconv.GenAIToolCallIDKey].(string)
			stepIdx, hasStep := call[semconv.TermaStepIndexKey].(int64)
			sev := antigravitySkillEvent(id, sourceAntigravityHook, stepIdx, hasStep, turn, skillName, semconv.TermaSkillSourceTool, in.ToolCall.Name, callID, contexttelemetry.AgentIdentity{})
			sev.Time = callAt
			env.EmitFor(r, sev)
		}
	}

	if len(files) == 0 || in.Error != "" {
		return nil
	}
	env = conv.at(env)
	ids := map[string]any{}
	for _, k := range []string{semconv.GenAIToolCallIDKey, semconv.TermaStepIndexKey, semconv.TermaTurnIDKey} {
		if v, ok := call[k]; ok {
			ids[k] = v
		}
	}
	env.Touch(r, sess, in.ToolCall.Name, files, ids)
	return nil
}

func antigravityToolCallAttrs(in *antigravityHookInput, turn string, version func() string) (map[string]any, bool) {
	a := hookrun.EvidenceAttrs(antigravityTool, sourceAntigravityHook, "PostToolUse")
	if in.ToolCall != nil && hookrun.ShortLabel(in.ToolCall.Name) {
		a[semconv.GenAIToolNameKey] = in.ToolCall.Name
	}
	if step, _, ok := hookrun.JSONNumber(in.StepIdx, true); ok {
		a[semconv.TermaStepIndexKey] = int64(step)
		a[semconv.GenAIToolCallIDKey] = "step-" + strconv.FormatUint(uint64(step), 10)
	}
	if _, named := a[semconv.GenAIToolNameKey]; !named {
		if _, identified := a[semconv.GenAIToolCallIDKey]; !identified {
			return nil, false
		}
	}
	if turn != "" {
		a[semconv.TermaTurnIDKey] = turn
	}
	hookrun.BoundedAttr(a, semconv.GenAIRequestModelKey, in.ModelName)
	a[semconv.TermaOperationStatusKey] = "completed"
	if in.Error != "" {
		a[semconv.TermaOperationStatusKey] = "error"
	}
	return withAgentVersion(a, version), true
}

func postInvocation(ctx context.Context, env hookrun.Env) error {
	return antigravityObserve(ctx, env, "PostInvocation")
}

func stop(ctx context.Context, env hookrun.Env) error {
	return antigravityObserve(ctx, env, "Stop")
}

func antigravityObserve(ctx context.Context, env hookrun.Env, hook string) error {
	reason := ""
	defer func() { antigravityStopOutput(env, reason) }()
	in, ok := antigravityInput(env)
	if !ok {
		return nil
	}
	if hook == "Stop" {
		reason = coachStop(env, in)
	}
	env.Cwd = in.cwd(env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		antigravitySkipCalls(env, in)
		return nil
	}
	_, acp := antigravityTrajectoryAppData(in)
	if hook == "PostInvocation" && !acp {
		invocation, _, invocationKnown := hookrun.JSONNumber(in.InvocationNum, true)
		if steps, _, stepsKnown := hookrun.JSONNumber(in.InitialNumSteps, true); invocationKnown && invocation == 0 && stepsKnown {
			endAntigravityTurnUnlessBegunAt(env, in.id(), int64(steps))
		}
	}
	turnEnded := hook == "Stop" || (hook == "PostInvocation" && acp)
	begun := antigravityTurnBegun(env, in.id())
	turn := antigravityTurnID(env, r, in.id())
	conv := openAntigravityConversation(ctx, env, r, in)
	defer conv.close()
	version := lazyAntigravityVersion(ctx, env)
	conv.version = version
	read := conv.read(ctx)
	model := conv.modelFor(ctx, -1, in.ModelName)
	if turnEnded {
		now := env.Time()
		if active, _ := r.Store.Active(now, 0); active != nil && active.ID == in.id() {
			active.UpdatedAt, active.Model = now, cmp.Or(model, active.Model)
			_ = r.Store.SetActive(*active)
		}
	}
	if conv.turn != "" && conv.turn != turn {
		turn = conv.turn
		if len(conv.turnBytes) > 0 {
			begun = conv.turnBytes
		}
	}
	if turnEnded {
		if conv.state.PendingPre != nil {
			conv.flushPendingPre(ctx, turn, time.Time{}, read)
		}
		endAntigravityTurnBegun(env, in.id(), begun)
	}
	obsIn := *in
	obsIn.ModelName = model
	conv.at(env).CaptureObservation(ctx, r, hookrun.Observation{
		Tool: antigravityTool, Source: sourceAntigravityHook, StateDir: antigravityObservationDir,
		SessionID: in.id(), Hook: hook, TurnID: turn, Attrs: antigravityObservationAttrs(&obsIn, hook, turn, read, version),
	})
	if turnEnded {
		conv.spoolTitle(ctx)
	}
	if hook == "PostInvocation" && acp && env.Spool != nil && env.Flush != nil {
		env.Flush()
	}
	return nil
}

func antigravityObservationAttrs(in *antigravityHookInput, hook, turn string, callsRead bool, version func() string) map[string]any {
	a := hookrun.EvidenceAttrs(antigravityTool, sourceAntigravityHook, hook)
	for _, k := range []string{semconv.TermaFundingStatusKey, semconv.TermaQuotaStatusKey, semconv.TermaAccountStatusKey} {
		a[k] = hookrun.StatusUnavailable
	}
	if !callsRead {
		a[semconv.TermaUsageStatusKey] = hookrun.StatusUnavailable
	}
	hookrun.BoundedAttr(a, semconv.GenAIRequestModelKey, in.ModelName)
	if turn != "" {
		a[semconv.TermaTurnIDKey] = turn
	}
	for k, v := range map[string]json.RawMessage{
		semconv.TermaInvocationNumberKey: in.InvocationNum, semconv.TermaInvocationInitialStepsKey: in.InitialNumSteps, semconv.TermaExecutionNumberKey: in.ExecutionNum,
	} {
		if value, _, ok := hookrun.JSONNumber(v, true); ok {
			a[k] = int64(value)
		}
	}
	if hook == "Stop" {
		if in.TerminationReason != "" && len(in.TerminationReason) <= 128 {
			a[semconv.TermaTerminationReasonKey] = in.TerminationReason
		}
		if in.FullyIdle != nil {
			a[semconv.TermaAgentFullyIdleKey] = *in.FullyIdle
		}
		a[semconv.TermaOperationStatusKey] = "ok"
		if in.Error != "" {
			a[semconv.TermaOperationStatusKey] = "error"
		}
	}
	return withAgentVersion(a, version)
}

func antigravitySkipCalls(env hookrun.Env, in *antigravityHookInput) {
	endAntigravityTurn(env, in.id())
}

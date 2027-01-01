package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/applypatch"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"

	"github.com/miradorlabs/terma-cli/internal/session"
)

var (
	codexFundingCursorDir = hookrun.AgentStateDir(name, "funding-cursors")
	codexReplyCursorDir   = hookrun.AgentStateDir(name, "reply-cursors")
	codexDesktopCursorDir = hookrun.AgentStateDir(name, "desktop-cursors")
	codexTitleStateDir    = hookrun.AgentStateDir(name, "titles")
)

const (
	sourceCodexRollout      = "codex_rollout"
	sourceCodexHook         = "codex_hook"
	sourceCodexSessionIndex = "codex_session_index"
	sourceCodexStateDB      = "codex_state_db"
)

const codexCaptureTimeout = time.Second

type codexNotify struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread-id"`
	TurnID   string `json:"turn-id"`
	Cwd      string `json:"cwd"`
	Model    string `json:"model"`
}

const codexTool = "codex"

func notifyHook(ctx context.Context, env hookrun.Env) error {
	if len(env.Args) == 0 {
		return nil
	}
	payload := env.Args[0]
	defer func() {
		if err := runPreviousNotify(ctx, env.ConfigDir, payload); err != nil {
			env.Logf("previous Codex notify: %v", err)
		}
	}()
	var n codexNotify
	if err := json.Unmarshal([]byte(payload), &n); err != nil {
		env.Logf("parse codex notify: %v", err)
		return nil
	}
	id := cmp.Or(n.ThreadID, n.TurnID)
	if !session.ValidID(id) {
		return nil
	}
	env.Cwd = cmp.Or(n.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	turn := &codexHookInput{SessionID: id, Cwd: n.Cwd, Model: n.Model, TurnID: n.TurnID}
	captureCodexFunding(ctx, env, r, turn)
	captureCodexDesktopActivity(ctx, env, r, turn)
	captureCodexTitle(ctx, env, r, turn, captureCodexReplies(ctx, env, r, turn))
	sess := env.NewSession(r, id, codexTool, n.Model)
	env.SetActive(r, sess)
	env.EmitStart(r, sess, nil)
	return nil
}

type codexHookInput struct {
	SessionID      string          `json:"session_id"`
	TranscriptPath string          `json:"transcript_path"`
	Event          string          `json:"hook_event_name"`
	Cwd            string          `json:"cwd"`
	Model          string          `json:"model"`
	TurnID         string          `json:"turn_id"`
	AgentID        string          `json:"agent_id"`
	AgentType      string          `json:"agent_type"`
	ToolName       string          `json:"tool_name"`
	PermissionMode string          `json:"permission_mode"`
	Prompt         string          `json:"prompt"`
	ToolUseID      string          `json:"tool_use_id"`
	ToolInput      json.RawMessage `json:"tool_input"`
}

func codexDesktopRoute(e hookrun.Env, r *hookrun.Repo) bool {
	return r.Collected() && slices.Contains(e.Agents, name)
}

func readCodexHookInput(r io.Reader) (*codexHookInput, error) {
	return checkCodexHookInput(hookrun.ReadInput[codexHookInput](r))
}

func readCodexToolInput(r io.Reader) (*codexHookInput, error) {
	return checkCodexHookInput(hookrun.ReadToolInput[codexHookInput](r, "command", "file_path", "path", "description"))
}

func checkCodexHookInput(in *codexHookInput, err error) (*codexHookInput, error) {
	if err != nil {
		return nil, err
	}
	if in.SessionID == "" {
		return nil, errors.New("hook input has no session_id")
	}
	return in, nil
}

func sessionStart(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if err := coachStart(env, in); err != nil {
		env.Logf("coach: %v", err)
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	sess := env.NewSession(r, in.SessionID, codexTool, in.Model)
	env.SetActive(r, sess)
	env.PruneManifests(r, sess.UpdatedAt)
	attrs := map[string]any{}
	if codexDesktopRoute(env, r) {
		attrs[semconv.TermaCaptureSurfaceKey] = semconv.TermaCaptureSurfaceDesktop
	}
	if spawn, status := rolloutSpawn(ctx, in.SessionID, in.TranscriptPath); status == hookrun.StatusPresent {
		codexSpawnAttrs(attrs, semconv.TermaSessionParentIDKey, spawn)
	}
	env.EmitStart(r, sess, attrs)
	return nil
}

func stop(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	settleExpected(env, r, in.SessionID)
	captureCodexFunding(ctx, env, r, in)
	captureCodexDesktopActivity(ctx, env, r, in)
	captureCodexTitle(ctx, env, r, in, captureCodexReplies(ctx, env, r, in))
	return nil
}

func sessionEnd(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	captureCodexFunding(ctx, env, r, in)
	captureCodexDesktopActivity(ctx, env, r, in)
	captureCodexTitle(ctx, env, r, in, captureCodexReplies(ctx, env, r, in))
	env.EndSession(r, in.SessionID, codexTool)
	return nil
}

func postToolUse(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexToolInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !session.ValidID(in.SessionID) {
		return nil
	}
	if err := coachTake(env, in, "PostToolUse", ""); err != nil {
		env.Logf("coach: %v", err)
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	sess := session.Session{ID: in.SessionID, Tool: codexTool, Model: in.Model}
	attrs := hookrun.AgentAttrs(map[string]any{}, in.AgentID, in.AgentType)
	if session.ValidID(in.AgentID) {
		attrs[semconv.TermaAgentIsSubagentKey] = true
		attrs[semconv.TermaAgentTypeKey] = hookrun.SubagentType(in.AgentType)
	}
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	captureCodexFunding(ctx, env, r, in)
	captureCodexDesktopActivity(ctx, env, r, in)
	captureCodexTitleThrottled(ctx, env, r, in, captureCodexReplies(ctx, env, r, in))
	candidates, commits := codexEditedPaths(in, env.Cwd)
	if len(candidates) == 0 {
		return nil
	}
	hookrun.BoundedAttr(attrs, semconv.GenAIToolCallIDKey, in.ToolUseID)
	if codexDesktopRoute(env, r) {
		attrs[semconv.TermaCaptureSurfaceKey] = semconv.TermaCaptureSurfaceDesktop
	}
	if len(commits) == 0 {
		switch in.ToolName {
		case codexPatchTool:
			env.Touch(r, sess, in.ToolName, candidates, attrs)
		case codexShellTool:
			env.ReportExpected(r, sess, candidates, in.ToolName, candidates, attrs)
		default:
			env.TouchGuessed(r, sess, in.ToolName, candidates, attrs)
		}
		return nil
	}
	env.ReportExpected(r, sess, candidates[commits[len(commits)-1]:], in.ToolName, candidates, attrs)
	return nil
}

func preToolUse(ctx context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if in.ToolName != codexShellTool || !session.ValidID(in.SessionID) {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	sess := session.Session{ID: in.SessionID, Tool: codexTool, Model: in.Model}
	paths, commits := codexEditedPaths(in, env.Cwd)
	if len(commits) > 0 {
		paths = paths[:commits[0]]
	}
	if len(paths) == 0 {
		return nil
	}
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	held := heldFiles(r, sess.Key())
	expect(env, r, sess, held, env.Expect(r, sess, paths))
	return nil
}

func codexEditedPaths(in *codexHookInput, cwd string) (paths []string, commits []int) {
	var input struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
	}
	_ = json.Unmarshal(in.ToolInput, &input)
	if in.ToolName == codexShellTool {
		return shellWrites(input.Command, cwd)
	}
	var out []string
	for _, p := range []string{input.FilePath, input.Path} {
		if p != "" {
			out = append(out, p)
		}
	}
	return append(out, applypatch.Paths(input.Command)...), nil
}

const codexShellTool = "Bash"

const codexPatchTool = "apply_patch"

const codexContentLimit = 16 << 10

func boundedCodexContent(s string) string {
	if len(s) > codexContentLimit {
		s = s[:codexContentLimit]
	}
	return strings.ToValidUTF8(s, "")
}

package hookrun

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

type Extension struct {
	Tool        string
	ClaimParent bool
}

func (x Extension) Events(prefix string) map[string]func(context.Context, Env) error {
	return map[string]func(context.Context, Env) error{
		prefix + "-session-start": x.sessionStart,
		prefix + "-prompt":        TurnStart,
		prefix + "-session-end":   x.sessionEnd,
		prefix + "-file-edit":     x.fileEdit,
		prefix + "-tool-reach":    noopHook,
	}
}

func noopHook(_ context.Context, _ Env) error { return nil }

type extensionHookInput struct {
	SessionID       string   `json:"session_id"`
	Cwd             string   `json:"cwd"`
	Model           string   `json:"model"`
	File            string   `json:"file"`
	Files           []string `json:"files"`
	Tool            string   `json:"tool"`
	ToolCallID      string   `json:"tool_call_id"`
	ParentSessionID string   `json:"parent_session_id"`
}

func readExtensionInput(r io.Reader) (*extensionHookInput, error) {
	in, err := ReadInput[extensionHookInput](r)
	if err != nil {
		return nil, err
	}
	if in.SessionID == "" {
		return nil, errors.New("hook input has no session_id")
	}
	return in, nil
}

func (x Extension) sessionStart(ctx context.Context, env Env) error {
	in, err := readExtensionInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	subagent := session.ValidID(in.ParentSessionID) && in.ParentSessionID != in.SessionID
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	sess := env.NewSession(r, in.SessionID, x.Tool, in.Model)
	if !subagent {
		env.Announce(r, sess, nil)
		return nil
	}
	env.StartSubagent(r, sess, in.ParentSessionID, x.ClaimParent, nil)
	return nil
}

func (e Env) StartSubagent(r *Repo, sess session.Session, parent string, claimParent bool, extra map[string]any) {
	e.PruneManifests(r, sess.UpdatedAt)
	if claimParent {
		e.parent = parent
	}
	attrs := map[string]any{semconv.TermaSessionParentIDKey: parent}
	maps.Copy(attrs, extra)
	e.EmitStart(r, sess, attrs)
}

func (x Extension) sessionEnd(ctx context.Context, env Env) error {
	in, err := readExtensionInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok {
		return nil
	}
	env.EndSession(r, in.SessionID, x.Tool)
	return nil
}

func (x Extension) fileEdit(ctx context.Context, env Env) error {
	in, err := readExtensionInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	paths := slices.DeleteFunc(append([]string{in.File}, in.Files...), func(p string) bool { return p == "" })
	if !session.ValidID(in.SessionID) || len(paths) == 0 {
		return nil
	}
	subagent := session.ValidID(in.ParentSessionID) && in.ParentSessionID != in.SessionID
	if subagent && x.ClaimParent {
		env.parent = in.ParentSessionID
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	attrs := map[string]any{}
	BoundedAttr(attrs, semconv.GenAIToolCallIDKey, in.ToolCallID)
	env.Touch(r, session.Session{ID: in.SessionID, Tool: x.Tool, Model: in.Model}, in.Tool, paths, attrs)
	return nil
}

func TurnStart(_ context.Context, env Env) error {
	_, err := readExtensionInput(env.Stdin)
	return err
}

func (x Extension) VerifyPrompt(ctx context.Context, env Env) error {
	in, err := readExtensionInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if env.Routing == nil || !session.ValidID(in.SessionID) {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	root, collected, placed := claimRoutedPlace(ctx, env, PayloadSession{ID: in.SessionID, Cwd: env.Cwd}, x.Tool)
	if collected && env.OnClaim != nil {
		env.OnClaim(root)
	}
	if !placed {
		return ErrPlacementFailed
	}
	return nil
}

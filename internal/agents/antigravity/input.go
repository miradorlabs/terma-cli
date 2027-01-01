package antigravity

import (
	"errors"
	"io"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func readAntigravityInput(r io.Reader) (*antigravityHookInput, error) {
	return checkAntigravityInput(hookrun.ReadInput[antigravityHookInput](r))
}

func readAntigravityToolInput(r io.Reader) (*antigravityHookInput, error) {
	names := []string{"command"}
	for _, tool := range antigravityPathTools {
		names = append(names, tool.keys...)
	}
	return checkAntigravityInput(hookrun.ReadToolInput[antigravityHookInput](r, names...))
}

func checkAntigravityInput(in *antigravityHookInput, err error) (*antigravityHookInput, error) {
	if err != nil {
		return nil, err
	}
	if !session.ValidID(in.id()) {
		return nil, errors.New("hook input has no safe conversationId")
	}
	return in, nil
}

func antigravityInput(env hookrun.Env) (*antigravityHookInput, bool) {
	return antigravityReadable(env, readAntigravityInput)
}

func antigravityReadable(env hookrun.Env, read func(io.Reader) (*antigravityHookInput, error)) (*antigravityHookInput, bool) {
	in, err := read(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		endAntigravityTurnInEnvironment(env)
		return nil, false
	}
	return in, true
}

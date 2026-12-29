package claude

import (
	"encoding/json"
	"errors"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's CLAUDE.md or AGENTS.md"}

func openCoach(env hookrun.Env, in *claudeHookInput) coach.Session {
	s, ok := env.OpenCoach(name, in.SessionID)
	if !ok || in.AgentID != "" || headlessRun(env.Getenv) {
		return coach.Session{}
	}
	return s
}

func startOutput(env hookrun.Env, in *claudeHookInput) error {
	var out promptOutput
	if notice := env.SignInNotice(in.Source, in.Cwd); notice != "" && in.AgentID == "" && !headlessRun(env.Getenv) && coach.PersonPresent(env.Getenv, printRun) {
		out.SystemMessage = notice
	}
	err := openCoach(env, in).Start(coachProfile, func(guide string) error {
		if guide == "" {
			return nil
		}
		out.HookSpecificOutput = promptContext{HookEventName: "SessionStart", AdditionalContext: guide}
		return emitOutput(env, out)
	})
	if out.HookSpecificOutput == (promptContext{}) {
		return errors.Join(err, emitOutput(env, out))
	}
	return err
}

func coachTake(env hookrun.Env, in *claudeHookInput, event, note string) error {
	return openCoach(env, in).Take(coachProfile, func(guide string) error { return emitContext(env, event, coach.Join(guide, note)) })
}

func emitContext(env hookrun.Env, event, text string) error {
	if text == "" {
		return nil
	}
	return emitOutput(env, promptOutput{HookSpecificOutput: promptContext{HookEventName: event, AdditionalContext: text}})
}

func emitOutput(env hookrun.Env, out promptOutput) error {
	if env.Stdout == nil || out == (promptOutput{}) {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(out)
}

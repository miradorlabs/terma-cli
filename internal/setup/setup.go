package setup

import (
	"context"
	"errors"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/config"
)

type Steps struct {
	SignIn        func(ctx context.Context, cfg *config.Config) (*config.Config, error)
	ChooseAgents  func(ctx context.Context, cfg *config.Config) ([]string, error)
	Recorded      func(names []string)
	SetupProjects func(ctx context.Context, cfg *config.Config) (config.Policy, error)
	SpoolKey      func(ctx context.Context, cfg *config.Config)
	HoldMachine   func(ctx context.Context) (func(), error)
	ConnectRelay  func(ctx context.Context, names []string) error
	MachineHooks  func(ctx context.Context, names []string) error
	CheckIn       func(ctx context.Context)
}

type Result struct {
	Agents []string
	Policy config.Policy
}

func Run(ctx context.Context, cfg *config.Config, s Steps) (Result, error) {
	if s.SignIn == nil || s.ChooseAgents == nil || s.SetupProjects == nil {
		return Result{}, errors.New("setup: sign-in, the agent choice and project setup are required")
	}
	cfg, err := s.SignIn(ctx, cfg)
	if err != nil {
		return Result{}, err
	}
	names, err := s.ChooseAgents(ctx, cfg)
	if err != nil {
		return Result{}, err
	}
	if err := config.UpdateProfile(cfg.Dir, cfg.ProfileName, func(p *config.Profile) { p.Harnesses = names }); err != nil {
		return Result{}, err
	}
	call(s.Recorded, names)

	pol, err := s.SetupProjects(ctx, cfg)
	if err != nil {
		return Result{}, err
	}
	cfg.Policy = pol
	if s.SpoolKey != nil {
		s.SpoolKey(ctx, cfg)
	}

	release := func() {}
	if s.HoldMachine != nil {
		unlock, err := s.HoldMachine(ctx)
		if err != nil {
			return Result{}, err
		}
		release = sync.OnceFunc(unlock)
		defer release()
	}
	if s.ConnectRelay != nil {
		if err := s.ConnectRelay(ctx, names); err != nil {
			return Result{}, err
		}
	}
	if s.MachineHooks != nil {
		if err := s.MachineHooks(ctx, names); err != nil {
			return Result{}, err
		}
	}
	release()
	if len(names) > 0 && s.CheckIn != nil {
		s.CheckIn(ctx)
	}
	return Result{Agents: names, Policy: pol}, nil
}

func call[T any](f func(T), v T) {
	if f != nil {
		f(v)
	}
}

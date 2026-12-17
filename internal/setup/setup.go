package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

type Steps struct {
	SignIn        func(ctx context.Context, cfg *config.Config) (*config.Config, error)
	ChooseAgents  func(ctx context.Context, cfg *config.Config) ([]string, error)
	Recorded      func(names []string)
	SetupProjects func(ctx context.Context, cfg *config.Config) (config.Policy, error)
	SpoolKey      func(ctx context.Context, cfg *config.Config)
	ConnectRelay  func(ctx context.Context, names []string) error
	MachineHooks  func(ctx context.Context, names []string) error
	CheckIn       func(ctx context.Context)
	Scoped        bool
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
	if err := config.UpdateProfile(cfg.Dir, cfg.ProfileName, func(p *config.Profile) { p.Harnesses = recordedHarnesses(p.Harnesses, names, s.Scoped) }); err != nil {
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

	if err := s.configureMachine(ctx, cfg.StateDir, names); err != nil {
		return Result{}, err
	}
	if len(names) > 0 && s.CheckIn != nil {
		s.CheckIn(ctx)
	}
	return Result{Agents: names, Policy: pol}, nil
}

func (s Steps) configureMachine(ctx context.Context, stateDir string, names []string) error {
	unlock, err := selfupdate.LockRefresh(ctx, stateDir, true)
	if err != nil {
		return fmt.Errorf("wait for terma's refresh of agent configs: %w", err)
	}
	defer unlock()
	if s.ConnectRelay != nil {
		if err := s.ConnectRelay(ctx, names); err != nil {
			return err
		}
	}
	if s.MachineHooks != nil {
		return s.MachineHooks(ctx, names)
	}
	return nil
}

func call[T any](f func(T), v T) {
	if f != nil {
		f(v)
	}
}

func recordedHarnesses(prev, names []string, scoped bool) []string {
	if !scoped {
		return names
	}
	out := slices.Clone(names)
	for _, n := range prev {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

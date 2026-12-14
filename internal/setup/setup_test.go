package setup

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func steps(log *[]string, pol config.Policy) Steps {
	note := func(s string) { *log = append(*log, s) }
	return Steps{
		SignIn:        func(_ context.Context, cfg *config.Config) (*config.Config, error) { note("sign-in"); return cfg, nil },
		ChooseAgents:  func(context.Context, *config.Config) ([]string, error) { note("choose"); return []string{"fake"}, nil },
		Recorded:      func([]string) { note("recorded") },
		SetupProjects: func(context.Context, *config.Config) (config.Policy, error) { note("projects"); return pol, nil },
		ConnectRelay:  func(context.Context, []string) error { note("relay"); return nil },
		SpoolKey:      func(context.Context, *config.Config) { note("spool-key") },
		MachineHooks:  func(context.Context, []string) error { note("machine-hooks"); return nil },
		CheckIn:       func(context.Context) { note("check-in") },
	}
}

func policy() config.Policy {
	return config.Policy{Mode: config.ModeRepo, OrganizationID: "org_a", AuthURL: "https://auth.example", ProjectID: "t1", FetchedAt: time.Now()}
}

func TestSetupRecordsThenActivatesThenConnects(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var log []string
	res, err := Run(t.Context(), &config.Config{Dir: dir, StateDir: dir, OrganizationID: "org_a", AuthURL: "https://auth.example"}, steps(&log, policy()))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sign-in", "choose", "recorded", "projects", "spool-key", "relay", "machine-hooks", "check-in"}
	if !slices.Equal(log, want) {
		t.Fatalf("steps = %v, want %v", log, want)
	}
	if !slices.Equal(res.Agents, []string{"fake"}) || res.Policy.ProjectID != "t1" {
		t.Fatalf("Result = %+v", res)
	}
	file, err := config.LoadFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := file.Profiles[config.DefaultProfile]; p == nil || !slices.Equal(p.Harnesses, []string{"fake"}) {
		t.Fatalf("profile = %+v", p)
	}
}

func TestSetupRefusesWhatItCannotDoSafely(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var log []string
	missing := steps(&log, policy())
	missing.SetupProjects = nil
	if _, err := Run(t.Context(), &config.Config{Dir: dir, StateDir: dir}, missing); err == nil {
		t.Fatal("ran without project setup")
	}
	cancelled := errors.New("cancelled")
	s := steps(&log, policy())
	s.ChooseAgents = func(context.Context, *config.Config) ([]string, error) { return nil, cancelled }
	log = nil
	if _, err := Run(t.Context(), &config.Config{Dir: dir, StateDir: dir}, s); !errors.Is(err, cancelled) {
		t.Fatalf("a cancelled choice: %v", err)
	}
	if file, _ := config.LoadFile(dir); file != nil && file.Profiles[config.DefaultProfile] != nil {
		t.Fatal("a cancelled setup recorded the profile")
	}
	if slices.Contains(log, "projects") {
		t.Fatalf("a cancelled setup carried on: %v", log)
	}
}

func TestSetupHoldsTheMachineWhileItStartsTheRelayAndWritesMachineHooks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var log []string
	s := steps(&log, policy())
	s.HoldMachine = func(context.Context) (func(), error) {
		log = append(log, "hold")
		return func() { log = append(log, "release") }, nil
	}
	if _, err := Run(t.Context(), &config.Config{Dir: dir, StateDir: dir, OrganizationID: "org_a", AuthURL: "https://auth.example"}, s); err != nil {
		t.Fatal(err)
	}
	want := []string{"sign-in", "choose", "recorded", "projects", "spool-key", "hold", "relay", "machine-hooks", "release", "check-in"}
	if !slices.Equal(log, want) {
		t.Fatalf("steps = %v, want %v", log, want)
	}

	log = nil
	s.HoldMachine = func(context.Context) (func(), error) { return nil, errors.New("busy") }
	if _, err := Run(t.Context(), &config.Config{Dir: dir, StateDir: dir, OrganizationID: "org_a", AuthURL: "https://auth.example"}, s); err == nil || slices.Contains(log, "relay") {
		t.Fatalf("setup went on without the machine: %v, steps %v", err, log)
	}
}

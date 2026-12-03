package cli

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestApplyLoginClearsTheServerKeySignIn(t *testing.T) {
	p := &config.Profile{OrganizationID: "org", Project: "project", ServerKeySignIn: true}
	applyLogin(p, &config.Config{Environment: config.EnvProd}, "")
	if p.ServerKeySignIn {
		t.Fatalf("profile after a sign-in = %+v", p)
	}
	p.OrganizationID, p.Project = "org", "project"
	applyLogin(p, &config.Config{Environment: config.EnvProd}, "")
	if p.Project != "project" || p.OrganizationID != "org" {
		t.Fatalf("a sign-in as the same person dropped their own choice: %+v", p)
	}
}

func TestApplyLoginPinsEnvironment(t *testing.T) {
	p := &config.Profile{}
	applyLogin(p, &config.Config{Environment: config.EnvDev}, "")
	if p.Environment != config.EnvDev {
		t.Fatalf("environment = %q, want %q", p.Environment, config.EnvDev)
	}
	applyLogin(p, &config.Config{Environment: config.EnvProd}, "")
	if p.Environment != "" {
		t.Fatalf("environment = %q after a production sign-in, want none", p.Environment)
	}
}

func TestALoginAfterAServerKeyDropsTheKeysProject(t *testing.T) {
	const account = "aaaaaaaaaaaaaaaa"
	p := &config.Profile{Account: account, OrganizationID: "org-a", Project: "project-t"}
	applyServerKey(p, &config.Config{Environment: config.EnvProd, OrganizationID: "org-x", Project: "project-x"})
	if p.Account != "" {
		t.Fatalf("a server key setup kept the person's account %q", p.Account)
	}
	applyLogin(p, &config.Config{Environment: config.EnvProd}, account)
	if p.ServerKeySignIn || p.OrganizationID != "" || p.Project != "" || p.Account != account {
		t.Fatalf("profile after signing in again = %+v; want the key's organization and project cleared", p)
	}
}

func TestALoginOverAServerKeyProfileSavedPairedDropsTheKeysProject(t *testing.T) {
	const account = "aaaaaaaaaaaaaaaa"
	p := &config.Profile{Account: account, OrganizationID: "org-x", Project: "project-x", ServerKeySignIn: true}
	applyLogin(p, &config.Config{Environment: config.EnvProd}, account)
	if p.ServerKeySignIn || p.OrganizationID != "" || p.Project != "" || p.Account != account {
		t.Fatalf("profile after signing in again = %+v; want the key's organization and project cleared", p)
	}
}

func TestApplyServerKeyStartsANewLaneOnlyForAnotherServerKeyProject(t *testing.T) {
	cfg := &config.Config{OrganizationID: "org", Project: "project-1", AuthURL: "https://auth.example"}
	p := &config.Profile{}
	applyServerKey(p, cfg)
	first := p.ServerKeyGeneration
	applyServerKey(p, cfg)
	if p.ServerKeyGeneration != first {
		t.Fatalf("setting up the same server-key project again moved the generation from %d to %d", first, p.ServerKeyGeneration)
	}
	for _, next := range []*config.Config{
		{OrganizationID: "org", Project: "project-2", AuthURL: "https://auth.example"},
		{OrganizationID: "org-2", Project: "project-2", AuthURL: "https://auth.example"},
		{OrganizationID: "org-2", Project: "project-2", AuthURL: "https://auth.other"},
	} {
		before := p.ServerKeyGeneration
		applyServerKey(p, next)
		if p.ServerKeyGeneration != before+1 || p.Project != next.Project || !p.ServerKeySignIn {
			t.Fatalf("switching server-key project to %+v left %+v (generation was %d)", next, p, before)
		}
	}
}

package cli

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestApplyLoginClearsTheServerKeySignIn(t *testing.T) {
	p := &config.Profile{OrganizationID: "org", Team: "team", ServerKeySignIn: true}
	applyLogin(p, &config.Config{Environment: config.EnvProd}, "")
	if p.ServerKeySignIn {
		t.Fatalf("profile after a sign-in = %+v", p)
	}
	p.OrganizationID, p.Team = "org", "team"
	applyLogin(p, &config.Config{Environment: config.EnvProd}, "")
	if p.Team != "team" || p.OrganizationID != "org" {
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

func TestALoginAfterAServerKeyDropsTheKeysTeam(t *testing.T) {
	const account = "aaaaaaaaaaaaaaaa"
	p := &config.Profile{Account: account, OrganizationID: "org-a", Team: "team-t"}
	applyServerKey(p, &config.Config{Environment: config.EnvProd, OrganizationID: "org-x", Team: "team-x"})
	if p.Account != "" {
		t.Fatalf("a server key setup kept the person's account %q", p.Account)
	}
	applyLogin(p, &config.Config{Environment: config.EnvProd}, account)
	if p.ServerKeySignIn || p.OrganizationID != "" || p.Team != "" || p.Account != account {
		t.Fatalf("profile after signing in again = %+v; want the key's organization and team cleared", p)
	}
}

func TestALoginOverAServerKeyProfileSavedPairedDropsTheKeysTeam(t *testing.T) {
	const account = "aaaaaaaaaaaaaaaa"
	p := &config.Profile{Account: account, OrganizationID: "org-x", Team: "team-x", ServerKeySignIn: true}
	applyLogin(p, &config.Config{Environment: config.EnvProd}, account)
	if p.ServerKeySignIn || p.OrganizationID != "" || p.Team != "" || p.Account != account {
		t.Fatalf("profile after signing in again = %+v; want the key's organization and team cleared", p)
	}
}

func TestApplyServerKeyStartsANewLaneOnlyForAnotherServerKeyProject(t *testing.T) {
	cfg := &config.Config{OrganizationID: "org", Team: "team-1", AuthURL: "https://auth.example"}
	p := &config.Profile{}
	applyServerKey(p, cfg)
	first := p.ServerKeyGeneration
	applyServerKey(p, cfg)
	if p.ServerKeyGeneration != first {
		t.Fatalf("setting up the same server-key project again moved the generation from %d to %d", first, p.ServerKeyGeneration)
	}
	for _, next := range []*config.Config{
		{OrganizationID: "org", Team: "team-2", AuthURL: "https://auth.example"},
		{OrganizationID: "org-2", Team: "team-2", AuthURL: "https://auth.example"},
		{OrganizationID: "org-2", Team: "team-2", AuthURL: "https://auth.other"},
	} {
		before := p.ServerKeyGeneration
		applyServerKey(p, next)
		if p.ServerKeyGeneration != before+1 || p.Team != next.Team || !p.ServerKeySignIn {
			t.Fatalf("switching server-key project to %+v left %+v (generation was %d)", next, p, before)
		}
	}
}

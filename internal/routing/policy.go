package routing

import (
	"cmp"
	"errors"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
)

func EffectivePolicy(stateDir string, fallback config.Policy, team string) config.Policy {
	p, ok, err := config.ReadPolicy(stateDir, team)
	switch {
	case err == nil && ok && p.AppliesTo(fallback.OrganizationID, fallback.AuthURL):
	case err == nil && !ok && (fallback.TeamID == "" || fallback.TeamID == team):
		p = fallback
	default:
		return config.NoPolicy("", "")
	}
	if p.Expired(time.Now()) {
		return config.NoPolicy(p.OrganizationID, p.AuthURL)
	}
	return p
}

func StorePolicy(cfg *config.Config, pol *config.Policy) error {
	if !pol.AppliesTo(cfg.OrganizationID, cfg.AuthURL) {
		return errors.New("the collection policy fetched belongs to another organization or environment")
	}
	path, err := config.PolicyPath(cfg.StateDir, pol.TeamID)
	if err != nil {
		return err
	}
	file, err := config.LoadFile(cfg.Dir)
	if err != nil {
		return err
	}
	profile := file.Profiles[cmp.Or(cfg.ProfileName, file.ActiveProfile)]
	if profile == nil {
		profile = &config.Profile{}
	}
	if profile.OrganizationID != "" && profile.OrganizationID != cfg.OrganizationID {
		return errors.New("organization changed while fetching collection policy")
	}
	if err := writePolicyFile(cfg.StateDir, path, pol); err != nil {
		return err
	}
	selects := profile.Team != pol.TeamID && (profile.Team == "" || cfg.Policy.TeamID == pol.TeamID)
	if profile.OrganizationID != "" && !selects {
		return nil
	}
	var rejected error
	err = config.UpdateProfile(cfg.Dir, cfg.ProfileName, func(p *config.Profile) {
		if p.Account != cfg.Account {
			rejected = errSignedInSince
			return
		}
		if p.OrganizationID == "" && cfg.OrganizationID != "" {
			p.SelectOrganization(cfg.OrganizationID, "")
		}
		switch {
		case p.OrganizationID != cfg.OrganizationID:
			rejected = errors.New("organization changed while fetching collection policy")
		case p.Team == "" || cfg.Policy.TeamID == pol.TeamID:
			if p.Team != pol.TeamID {
				p.TeamName = ""
			}
			p.Team = pol.TeamID
		}
	})
	if err != nil {
		return err
	}
	return rejected
}

func StoreTeamPolicy(stateDir string, t Team) error {
	pol := t.Policy
	if !t.owns(pol) {
		return errors.New("a project's collection policy is stored only with its project, organization and environment")
	}
	pol = sanitizeTeamPolicy(pol, t.Personal)
	path, err := config.PolicyPath(stateDir, pol.TeamID)
	if err != nil {
		return err
	}
	return writePolicyFile(stateDir, path, &pol)
}

func writePolicyFile(stateDir, path string, pol *config.Policy) error {
	return flock.Locked(path, 5*time.Second, func() error {
		prev, ok, _ := config.ReadPolicy(stateDir, pol.TeamID)
		if ok && prev.OrganizationID == pol.OrganizationID && prev.AuthURL == pol.AuthURL && prev.Revision > pol.Revision {
			return errors.New("collection policy revision moved backwards")
		}
		return config.WritePolicy(stateDir, *pol)
	})
}

var errSignedInSince = errors.New("signed in as someone else while fetching collection policy")

func ValidatedPolicy(cfg *config.Config, team string) (config.Policy, bool) {
	cached, ok, err := config.ReadPolicy(cfg.StateDir, team)
	if err != nil {
		return config.Policy{}, false
	}
	if ok && !cached.AppliesTo(cfg.OrganizationID, cfg.AuthURL) {
		ok = false
	}
	if !ok && cfg.Policy.TeamID == team && cfg.Policy.AppliesTo(cfg.OrganizationID, cfg.AuthURL) && !cfg.Policy.FetchedAt.IsZero() {
		cached, ok = cfg.Policy, true
	}
	return cached, ok
}

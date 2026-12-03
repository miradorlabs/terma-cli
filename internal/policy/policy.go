package policy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const RefreshInterval = time.Minute

type Source struct {
	Version string
}

func (s Source) Fetch(ctx context.Context, cfg *config.Config) (config.Policy, error) {
	switch {
	case config.PolicyStub() != "":
		return s.fetch(ctx, cfg, api.NewAnonymous(cfg.AuthURL, s.Version))
	case cfg.ServerKeySignIn:
		if cfg.ProjectID != cfg.Project {
			return config.Policy{}, fmt.Errorf("this machine is set up with project %s's server key, which fetches only that project's policy, not project %s's", cfg.Project, cfg.ProjectID)
		}
		if cfg.AuthURL != cfg.ServerKeyAuthURL {
			return config.Policy{}, fmt.Errorf("this machine's server key was set up against %s, not %s — run `terma setup` with TERMA_API_KEY set", cfg.ServerKeyAuthURL, cfg.AuthURL)
		}
		key, err := keystore.Get(cfg.Dir, cfg.ProjectID)
		if err != nil {
			return config.Policy{}, err
		}
		if key == "" {
			return config.Policy{}, fmt.Errorf("no server key for project %s on this machine — run `terma setup` with TERMA_API_KEY set", cfg.ProjectID)
		}
		return s.FetchWithKey(ctx, cfg, key)
	}
	cred, err := auth.LoadCredential(cfg.Dir, cfg.ProfileName)
	if err != nil {
		return config.Policy{}, err
	}
	if cfg.OrganizationID == "" {
		return config.Policy{}, errors.New("no organization is chosen — run `terma setup`")
	}
	policyConfig := *cfg
	policyConfig.APIKey = ""
	client, err := api.New(&policyConfig, api.Options{Version: s.Version, ProjectID: cfg.ProjectID, Credential: cred})
	if err != nil {
		return config.Policy{}, err
	}
	return s.fetch(ctx, cfg, client)
}

func (s Source) FetchWithKey(ctx context.Context, cfg *config.Config, key string) (config.Policy, error) {
	keyed := *cfg
	keyed.APIKey = key
	client, err := api.New(&keyed, api.Options{Version: s.Version, ProjectID: cfg.ProjectID})
	if err != nil {
		return config.Policy{}, err
	}
	return s.fetch(ctx, cfg, client)
}

func (s Source) fetch(ctx context.Context, cfg *config.Config, client *api.Client) (config.Policy, error) {
	pol, err := client.CollectionPolicy(ctx)
	if err != nil {
		return config.Policy{}, fmt.Errorf("fetch the organization's collection policy: %w", err)
	}
	pol.OrganizationID, pol.AuthURL = cfg.OrganizationID, cfg.AuthURL
	pol.ProjectID = cmp.Or(cfg.ProjectID, pol.DefaultProjectID)
	if pol.Global() && config.PolicyStub() == "" {
		pol.DefaultProjectID = cfg.ProjectID
	}
	return pol, nil
}

func (s Source) Refresh(ctx context.Context, cfg *config.Config) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pol, err := s.Fetch(ctx, cfg)
	if err != nil {
		return err
	}
	if err := routing.StorePolicy(cfg, &pol); err != nil {
		return err
	}
	cfg.Policy = pol
	return nil
}

func (s Source) Current(ctx context.Context, cfg *config.Config, project string) (config.Policy, error) {
	cached, ok := routing.ValidatedPolicy(cfg, project)
	if ok && time.Since(cached.FetchedAt) < RefreshInterval {
		return cached, nil
	}
	scoped := *cfg
	scoped.ProjectID = project
	if err := s.Refresh(ctx, &scoped); err != nil {
		if ok && !cached.Expired(time.Now()) {
			return cached, nil
		}
		return config.Policy{}, err
	}
	return scoped.Policy, nil
}

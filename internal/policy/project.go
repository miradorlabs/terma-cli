package policy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const projectRefreshTimeout = 10 * time.Second

var ErrOtherEnvironment = errors.New("the project was selected in another environment than this profile's")

var ErrCredentialAccount = errors.New("stored sign-in belongs to another account")

func (s Source) FetchProject(ctx context.Context, cfg *config.Config, account string, t routing.Project) (config.Policy, error) {
	if t.ProjectID == "" || t.OrganizationID == "" || t.AuthURL == "" {
		return config.Policy{}, errors.New("a project is fetched only with its project, organization and environment")
	}
	if t.AuthURL != cfg.AuthURL {
		return config.Policy{}, fmt.Errorf("project %s: %w (%s, not %s)", t.ProjectID, ErrOtherEnvironment, t.AuthURL, cfg.AuthURL)
	}
	scoped := *cfg
	scoped.ProjectID, scoped.OrganizationID, scoped.APIKey = t.ProjectID, t.OrganizationID, ""
	var client *api.Client
	switch {
	case config.PolicyStub() != "":
		client = api.NewAnonymous(t.AuthURL, s.Version)
	case cfg.ServerKeySignIn:
		if account != sendas.NoPersonLane {
			return config.Policy{}, fmt.Errorf("project %s: %w", t.ProjectID, ErrCredentialAccount)
		}
		if t.ProjectID != cfg.Project {
			return config.Policy{}, fmt.Errorf("this machine is set up with project %s's server key, which fetches only that project's policy, not project %s's", cfg.Project, t.ProjectID)
		}
		if cfg.AuthURL != cfg.ServerKeyAuthURL {
			return config.Policy{}, fmt.Errorf("this machine's server key was set up against %s, not %s — run `terma setup` with TERMA_API_KEY set", cfg.ServerKeyAuthURL, cfg.AuthURL)
		}
		key, err := keystore.Get(cfg.Dir, t.ProjectID)
		if err != nil {
			return config.Policy{}, err
		}
		if key == "" {
			return config.Policy{}, fmt.Errorf("no server key for project %s on this machine — run `terma setup` with TERMA_API_KEY set", t.ProjectID)
		}
		scoped.APIKey = key
		if client, err = api.New(&scoped, api.Options{Version: s.Version, ProjectID: t.ProjectID}); err != nil {
			return config.Policy{}, err
		}
	default:
		var err error
		if client, err = s.personClient(&scoped, account, t); err != nil {
			return config.Policy{}, err
		}
	}
	pol, err := client.CollectionPolicy(ctx)
	if err != nil {
		return config.Policy{}, fmt.Errorf("fetch project %s's collection policy: %w", t.ProjectID, err)
	}
	pol.OrganizationID, pol.AuthURL, pol.ProjectID = t.OrganizationID, t.AuthURL, t.ProjectID
	if pol.Global() && config.PolicyStub() == "" {
		pol.DefaultProjectID = t.ProjectID
	}
	return pol, nil
}

func (s Source) personClient(scoped *config.Config, account string, t routing.Project) (*api.Client, error) {
	if account == "" || account == sendas.NoPersonLane {
		return nil, fmt.Errorf("project %s: %w", t.ProjectID, ErrCredentialAccount)
	}
	cred, err := auth.LoadCredential(scoped.Dir, scoped.ProfileName)
	if err != nil {
		return nil, err
	}
	if cred.Account() != account {
		return nil, fmt.Errorf("project %s: %w", t.ProjectID, ErrCredentialAccount)
	}
	return api.New(scoped, api.Options{Version: s.Version, ProjectID: t.ProjectID, Credential: cred})
}

func (s Source) RefreshProject(ctx context.Context, cfg *config.Config, account string, t routing.Project) (routing.Refresh, error) {
	ctx, cancel := context.WithTimeout(ctx, projectRefreshTimeout)
	defer cancel()
	r := routing.Refresh{EnrollmentID: t.EnrollmentID, Epoch: t.Epoch}
	pol, err := s.FetchProject(ctx, cfg, account, t)
	r.At = time.Now().UTC()
	if err != nil {
		r.Failure = Classify(err)
		return r, err
	}
	r.Policy = &pol
	return r, nil
}

func Classify(err error) routing.ErrorClass {
	if err == nil {
		return ""
	}
	var apiErr *api.Error
	var otherEnv *auth.ErrWrongEnvironment
	switch {
	case errors.As(err, &apiErr) && apiErr.OrgNotAccessible():
		return routing.OrgAccessLost
	case errors.As(err, &apiErr) && apiErr.ProjectNotFound():
		return routing.Terminal
	case errors.Is(err, auth.ErrSignInRetired),
		errors.Is(err, auth.ErrNotLoggedIn),
		errors.Is(err, ErrCredentialAccount),
		errors.As(err, &otherEnv),
		errors.As(err, &apiErr) && (apiErr.Unauthenticated() && !apiErr.WebPage || apiErr.SignInRetired()):
		return routing.SignIn
	}
	return routing.Transient
}

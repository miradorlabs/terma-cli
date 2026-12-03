package daemon

import (
	"errors"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const keychainRetry = 30 * time.Second

type ResolverDeps struct {
	AgentName    func(tool string) string
	RelayTargets func(selected []string) []string
	Endpoint     func(projectID string, serverKey bool) string
	User         func(projectID, endpoint string) string
}

func Resolver(cfg *config.Config, r ResolverDeps) func(claim.Claim) (relay.Policy, error) {
	var mu sync.Mutex
	var lockedUntil time.Time
	var lockedErr error
	projectKey := func(c claim.Claim) (string, error) {
		mu.Lock()
		if time.Now().Before(lockedUntil) {
			err := lockedErr
			mu.Unlock()
			return "", err
		}
		mu.Unlock()
		key, err := keystore.GetFor(cfg.Dir, r.AgentName(c.Tool), c.ProjectID)
		if key == "" && err == nil {
			key, err = keystore.Get(cfg.Dir, c.ProjectID)
		}
		if err != nil {
			if secret.IsUnavailable(err) {
				mu.Lock()
				lockedUntil, lockedErr = time.Now().Add(keychainRetry), err
				mu.Unlock()
			}
			return "", err
		}
		if key == "" {
			return "", relay.ErrNoKey
		}
		return key, nil
	}
	return func(c claim.Claim) (relay.Policy, error) {
		org, chosen, serverKey := cfg.Policy, cfg.Harnesses, cfg.ServerKeySignIn
		if file, err := config.LoadFile(cfg.Dir); err != nil {
			return relay.Policy{}, err
		} else if p := file.Profiles[cfg.ProfileName]; p == nil && cfg.ProfileName != "" {
			return relay.Policy{}, errors.New("profile removed; restart the relay")
		} else if p != nil {
			chosen, serverKey = p.Harnesses, p.ServerKeySignIn
			if p.OrganizationID != cfg.OrganizationID {
				return relay.Policy{}, errors.New("organization changed; restart the relay")
			}
			if p.Account != cfg.Account {
				return relay.Policy{}, errors.New("signed in as someone else; restart the relay")
			}
			if stored, ok, err := config.ReadPolicy(cfg.StateDir, p.Project); err != nil || !ok || !stored.AppliesTo(cfg.OrganizationID, cfg.AuthURL) {
				org = config.NoPolicy(cfg.OrganizationID, cfg.AuthURL)
			} else {
				org = stored
			}
		}
		want := cfg.Account
		if serverKey {
			want = sendas.NoPersonLane
		}
		if !c.CatchAll && c.Account != want {
			return relay.Policy{}, errors.New("the session was claimed under another sign-in")
		}
		key := ""
		if serverKey {
			var err error
			if key, err = projectKey(c); err != nil {
				return relay.Policy{}, err
			}
		}
		globalPrimary := org.Global() && (org.ProjectID == "" || org.ProjectID == c.ProjectID)
		org = routing.EffectivePolicy(cfg.StateDir, org, c.ProjectID)
		if cfg.ProfileName != "" && org.FetchedAt.IsZero() && config.PolicyStub() == "" {
			return relay.Policy{}, errors.New("no validated collection policy for this project")
		}
		in := Capture{Org: org, Primary: globalPrimary, Agents: r.RelayTargets(chosen), Repository: c.Repository}
		if c.Tool != "" {
			in.Harness = r.AgentName(c.Tool)
		}
		pol := CapturePolicy(in)
		pol.Endpoint, pol.Key, pol.Account = r.Endpoint(c.ProjectID, serverKey), key, cfg.Account
		if r.User != nil {
			pol.User = r.User(c.ProjectID, pol.Endpoint)
			if pol.User != "" {
				pol.UserAccount = auth.AccountKey(cfg.AuthURL, pol.User)
			}
		}
		return pol, nil
	}
}

func CatchAll(policy func() config.Policy) func() (claim.Claim, bool) {
	var mu sync.Mutex
	var at time.Time
	var cached config.Policy
	return func() (claim.Claim, bool) {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(at) > time.Second {
			cached, at = policy(), time.Now()
		}
		if !cached.Global() || cached.DefaultProjectID == "" {
			return claim.Claim{}, false
		}
		return claim.Claim{ProjectID: cached.DefaultProjectID, CatchAll: true}, true
	}
}

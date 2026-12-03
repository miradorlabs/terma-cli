package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	DefaultRepairEvery    = time.Minute
	DefaultRepairDiscover = 5 * time.Second
)

func (d Deps) RepairDefaults(ctx context.Context, onChange func(enrollments ...string)) {
	if d.DefaultTeam == nil || d.LiveAccount == nil {
		return
	}
	every, discover := cmpDuration(d.RepairEvery, DefaultRepairEvery), cmpDuration(d.RepairDiscover, DefaultRepairDiscover)
	next := map[string]time.Time{}
	for {
		now := time.Now()
		for _, cp := range d.committedRoutings() {
			name := cp.cfg.ProfileName
			if !needsDefault(cp.st) || now.Before(next[name]) {
				continue
			}
			next[name] = now.Add(every)
			if id, err := d.RepairDefault(ctx, cp.cfg); err == nil && id != "" && onChange != nil {
				onChange()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(discover):
		}
	}
}

func cmpDuration(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

func needsDefault(st routing.State) bool {
	_, ok := st.Default()
	return st.PersonLane() && !ok
}

var errDefaultLaneChanged = errors.New("this profile signed in as another account while its default project was looked up")

func (d Deps) RepairDefault(ctx context.Context, cfg *config.Config) (string, error) {
	if d.DefaultTeam == nil || d.LiveAccount == nil {
		return "", errors.New("no default-project lookup is configured")
	}
	st, found, err := routing.Load(cfg.StateDir, cfg.ProfileName)
	switch {
	case err != nil:
		return "", err
	case !found:
		return "", routing.ErrNoState
	case st.Account != expectedAccount(cfg):
		return "", fmt.Errorf("%w: the routing state is %s's, the profile %s's", routing.ErrAccountMismatch, st.Account, expectedAccount(cfg))
	case !needsDefault(st):
		return "", nil
	case d.LiveAccount(cfg) != st.Account:
		return "", fmt.Errorf("%w: %w", routing.ErrAccountMismatch, errDefaultLaneChanged)
	}
	def, err := d.DefaultTeam(ctx, cfg, st.Account)
	if err != nil {
		return "", err
	}
	gen := st.Generation
	var id string
	var contradiction error
	listed := true
	committed, err := routing.Update(cfg.StateDir, cfg.ProfileName, routing.Expect{Account: st.Account, StateID: st.StateID, Generation: &gen}, func(s *routing.State) error {
		if d.LiveAccount(cfg) != s.Account {
			return fmt.Errorf("%w: %w", routing.ErrAccountMismatch, errDefaultLaneChanged)
		}
		if contradiction = s.ObserveDefault(def.TeamID, &listed, def.Policy.Default, def.Policy.DefaultKnown); contradiction != nil {
			return nil
		}
		var err error
		if id, _, err = s.EnsureDefault(def.OrganizationID, cfg.AuthURL, def); err == nil {
			err = s.CheckSelection()
		}
		return err
	})
	switch {
	case err != nil:
		return "", err
	case contradiction != nil:
		if d.Logf != nil {
			d.Logf("profile %s: %v", cfg.ProfileName, contradiction)
		}
		return "", contradiction
	}
	if t, ok := committed.Team(id); ok {
		_ = routing.StoreTeamPolicy(cfg.StateDir, t)
	}
	return id, nil
}

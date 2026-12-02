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

const defaultRepairAttempts = 4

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
				onChange(enrollmentsOf(cp.cfg, id)...)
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
	return st.PersonLane() && !st.DefaultSettled()
}

var errDefaultLaneChanged = errors.New("this profile signed in as another account while its default project was looked up")

func (d Deps) RepairDefault(ctx context.Context, cfg *config.Config) (string, error) {
	if d.DefaultTeam == nil || d.LiveAccount == nil {
		return "", errors.New("no default-project lookup is configured")
	}
	var def routing.Team
	fetchedFor := ""
	for range defaultRepairAttempts {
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
		}
		if d.LiveAccount(cfg) != st.Account {
			return "", fmt.Errorf("%w: %w", routing.ErrAccountMismatch, errDefaultLaneChanged)
		}
		if fetchedFor != st.Account {
			var err error
			if def, err = d.DefaultTeam(ctx, cfg, st.Account); err != nil {
				return "", err
			}
			fetchedFor = st.Account
		}
		gen := st.Generation
		var id string
		var changed bool
		committed, err := routing.UpdateSelection(cfg.StateDir, cfg.ProfileName, routing.Expect{Account: st.Account, StateID: st.StateID, Generation: &gen}, func(s *routing.State) error {
			if d.LiveAccount(cfg) != s.Account {
				return fmt.Errorf("%w: %w", routing.ErrAccountMismatch, errDefaultLaneChanged)
			}
			var err error
			id, changed, err = s.EnsureDefault(def.OrganizationID, cfg.AuthURL, def)
			return err
		})
		switch {
		case err == nil && !changed:
			return "", nil
		case err == nil:
			if t, ok := committed.Team(id); ok {
				_ = routing.StoreTeamPolicy(cfg.StateDir, t)
			}
			return id, nil
		case errors.Is(err, routing.ErrStaleGeneration):
			continue
		default:
			return "", err
		}
	}
	return "", routing.ErrStaleGeneration
}

func enrollmentsOf(cfg *config.Config, id string) []string {
	st, found, err := routing.Load(cfg.StateDir, cfg.ProfileName)
	if err != nil || !found {
		return []string{id}
	}
	ids := make([]string, 0, len(st.Teams))
	for _, t := range st.Teams {
		ids = append(ids, t.EnrollmentID)
	}
	return ids
}

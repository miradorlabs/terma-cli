package daemon

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const RefusedRecheck = 24 * time.Hour

func BindProjects(d Deps, cfg *config.Config, opts *relay.Options) (worker func(context.Context), onRelay func(*relay.Relay)) {
	projects := d.Projects(cfg)
	var activeRelay atomic.Pointer[relay.Relay]
	ref := d.ProjectRefresher(func(enrollments ...string) {
		projects.Invalidate()
		if r := activeRelay.Load(); r != nil {
			r.OnStateChange(enrollments...)
		}
	})
	opts.Router = projects
	opts.NudgeRefresh = ref.Nudge
	return ref.Run, func(r *relay.Relay) { activeRelay.Store(r) }
}

func (d Deps) ProjectRefresher(onChange func(enrollments ...string)) *PolicyRefresher {
	var ref *PolicyRefresher
	clock := func() time.Time {
		if ref != nil && ref.Now != nil {
			return ref.Now()
		}
		return time.Now()
	}
	var ownerMu sync.Mutex
	owners := map[string]string{}
	find := func(enrollment string) (committedProfile, routing.Project, bool) {
		ownerMu.Lock()
		hint := owners[enrollment]
		ownerMu.Unlock()
		cp, t, ok := d.findCommitted(enrollment, hint)
		if ok {
			ownerMu.Lock()
			owners[enrollment] = cp.cfg.ProfileName
			ownerMu.Unlock()
		}
		return cp, t, ok
	}
	ref = &PolicyRefresher{
		Interval: PolicyRefreshInterval,
		Discover: 5 * time.Second,
		Projects: func() []string {
			profiles := d.committedRoutings()
			if len(profiles) == 0 {
				return nil
			}
			var ids []string
			seen := map[string]bool{}
			ownerMu.Lock()
			for _, cp := range profiles {
				for _, t := range cp.st.Projects {
					if seen[t.EnrollmentID] {
						continue
					}
					seen[t.EnrollmentID] = true
					owners[t.EnrollmentID] = cp.cfg.ProfileName
					ids = append(ids, t.EnrollmentID)
				}
			}
			ownerMu.Unlock()
			return ids
		},
		Fetched: func(enrollment string) time.Time {
			_, t, ok := find(enrollment)
			if !ok {
				return time.Time{}
			}
			if t.StateAt(clock()) == routing.Refused {
				return t.RefusedAt
			}
			return t.Policy.FetchedAt
		},
		Every: func(enrollment string) time.Duration {
			if _, t, ok := find(enrollment); ok && t.StateAt(clock()) == routing.Refused {
				return RefusedRecheck
			}
			return PolicyRefreshInterval
		},
		Refresh: func(ctx context.Context, enrollment string) error {
			cp, t, ok := find(enrollment)
			if !ok || d.RefreshProject == nil {
				return nil
			}
			return d.refreshProject(ctx, cp, t, onChange)
		},
	}
	return ref
}

type committedProfile struct {
	cfg *config.Config
	st  routing.State
}

func (d Deps) committedFor(name string, active *config.Config) (committedProfile, bool) {
	cfg := active
	if active == nil || name != active.ProfileName {
		var err error
		switch {
		case d.LoadProfile != nil:
			cfg, err = d.LoadProfile(name)
		case active != nil && active.Dir != "":
			cfg, err = config.Load(active.Dir, active.StateDir, config.Overrides{Profile: name})
		default:
			return committedProfile{}, false
		}
		if err != nil || cfg == nil {
			return committedProfile{}, false
		}
	}
	return loadCommitted(cfg)
}

func loadCommitted(cfg *config.Config) (committedProfile, bool) {
	if cfg == nil {
		return committedProfile{}, false
	}
	st, ok, err := routing.Load(cfg.StateDir, cfg.ProfileName)
	want := expectedAccount(cfg)
	if err != nil || !ok || want == "" || st.Account != want {
		return committedProfile{}, false
	}
	return committedProfile{cfg: cfg, st: st}, true
}

func (d Deps) committedRoutings() []committedProfile {
	if d.LoadConfig == nil {
		return nil
	}
	active, err := d.LoadConfig()
	if err != nil || active == nil {
		return nil
	}
	var out []committedProfile
	seen := map[string]bool{}
	try := func(name string) {
		if name != "" {
			if seen[name] {
				return
			}
			seen[name] = true
		}
		if cp, ok := d.committedFor(name, active); ok {
			out = append(out, cp)
		}
	}
	try(active.ProfileName)
	if d.ActiveProfile != nil {
		if name := d.ActiveProfile(); name != "" {
			try(name)
		}
	}
	if active.Dir != "" {
		if f, err := config.LoadFile(active.Dir); err == nil {
			for _, name := range slices.Sorted(maps.Keys(f.Profiles)) {
				if name != "" {
					try(name)
				}
			}
		}
	}
	return out
}

func (d Deps) findCommitted(enrollment, hint string) (committedProfile, routing.Project, bool) {
	if hint != "" && d.LoadConfig != nil {
		if active, err := d.LoadConfig(); err == nil && active != nil {
			if cp, ok := d.committedFor(hint, active); ok {
				if t, has := cp.st.Project(enrollment); has {
					return cp, t, true
				}
			}
		}
	}
	for _, cp := range d.committedRoutings() {
		if t, has := cp.st.Project(enrollment); has {
			return cp, t, true
		}
	}
	return committedProfile{}, routing.Project{}, false
}

func (d Deps) refreshProject(ctx context.Context, cp committedProfile, t routing.Project, onChange func(...string)) error {
	cfg, st := cp.cfg, cp.st
	enrollment := t.EnrollmentID
	epochs := map[string]int64{}
	for _, tm := range st.Projects {
		if tm.OrganizationID == t.OrganizationID && tm.AuthURL == t.AuthURL {
			epochs[tm.EnrollmentID] = tm.Epoch
		}
	}
	r, fetchErr := d.RefreshProject(ctx, cfg, st.Account, t)
	var applied bool
	var changed []string
	committed, err := routing.Update(cfg.StateDir, cfg.ProfileName, routing.Expect{Account: st.Account}, func(s *routing.State) error {
		changed = nil
		if r.Failure == routing.OrgAccessLost && t.OrganizationID != "" && t.AuthURL != "" {
			for _, tm := range s.Projects {
				if tm.OrganizationID == t.OrganizationID && tm.AuthURL == t.AuthURL {
					if want, ok := epochs[tm.EnrollmentID]; ok && tm.Epoch == want {
						changed = append(changed, tm.EnrollmentID)
					}
				}
			}
			applied = s.ApplyOrgAccessLost(t.OrganizationID, t.AuthURL, epochs, r.At)
			if !applied {
				changed = nil
			}
			return nil
		}
		var uerr error
		applied, uerr = s.ApplyRefresh(r)
		if uerr != nil {
			return uerr
		}
		if applied && (r.Policy != nil || r.Failure != routing.Transient) {
			changed = []string{enrollment}
		}
		return nil
	})
	if err == nil && applied {
		if r.Policy != nil {
			if tm, has := committed.Project(enrollment); has {
				_ = routing.StoreProjectPolicy(cfg.StateDir, tm)
			}
		}
		if len(changed) > 0 && onChange != nil {
			onChange(changed...)
		}
	}
	return errors.Join(fetchErr, err)
}

package daemon

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type profileRoute struct {
	cfg        *config.Config
	st         routing.State
	router     *routing.Router
	ok         bool
	unreadable bool
	onDisk     string
	departed   []routing.Departure
	loadedAt   time.Time
}

func (pr profileRoute) mayHold(account string) bool {
	if pr.ok {
		return pr.st.Account == account
	}
	return pr.cfg == nil || pr.unreadable || expectedAccount(pr.cfg) == account || pr.onDisk == account
}

func (pr profileRoute) mayReturn(account, enrollment string) bool {
	return slices.ContainsFunc(pr.departed, func(d routing.Departure) bool {
		return d.Account == account && d.EnrollmentID == enrollment
	})
}

func expectedAccount(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if cfg.ServerKeySignIn {
		return sendas.NoPersonLane
	}
	return cfg.Account
}

func (t *Projects) Active() bool { return true }

func (t *Projects) Invalidate() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.activeAt = time.Time{}
	for _, pr := range t.profiles {
		pr.loadedAt = time.Time{}
	}
}

func (t *Projects) activeProfile(fresh bool) string {
	now := t.deps.Now()
	if !fresh {
		t.mu.Lock()
		if t.active != "" && now.Sub(t.activeAt) < t.ttl {
			defer t.mu.Unlock()
			return t.active
		}
		t.mu.Unlock()
	}
	name := t.cfg.ProfileName
	if t.deps.Active != nil {
		name = cmp.Or(t.deps.Active(), name)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.active, t.activeAt = name, now
	return name
}

func (t *Projects) route(profile string, fresh bool) profileRoute {
	if profile == "" {
		profile = t.cfg.ProfileName
	}
	now := t.deps.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	pr := t.profiles[profile]
	if pr == nil {
		pr = &profileRoute{}
		t.profiles[profile] = pr
	}
	if !fresh && !pr.loadedAt.IsZero() && now.Sub(pr.loadedAt) < t.ttl {
		return *pr
	}
	pr.loadedAt = now
	if t.cfg.StateDir == "" || profile == "" {
		pr.st, pr.cfg, pr.router, pr.ok, pr.unreadable, pr.onDisk, pr.departed = routing.State{}, nil, nil, false, false, "", nil
		return *pr
	}
	st, found, err := routing.Load(t.cfg.StateDir, profile)
	pr.unreadable, pr.onDisk, pr.departed = err != nil, st.Account, st.Departed
	cfg := t.profileConfig(profile)
	want := expectedAccount(cfg)
	switch {
	case err != nil || !found || cfg == nil || want == "" || st.Account != want:
		pr.st, pr.cfg, pr.router, pr.ok = routing.State{}, cfg, nil, false
	default:
		if !pr.ok || pr.router == nil || !routing.SameGeneration(st, pr.st) {
			pr.router = routing.NewRouter(st)
		}
		pr.st, pr.cfg, pr.ok = st, cfg, true
	}
	return *pr
}

func (t *Projects) profileConfig(name string) *config.Config {
	if t.deps.Profile == nil {
		c := *t.cfg
		c.ProfileName = name
		return &c
	}
	c, err := t.deps.Profile(name)
	if err != nil {
		return nil
	}
	return c
}

func (t *Projects) owner(enrollment, account string, fresh bool) (pr profileRoute, found, waits bool) {
	t.mu.Lock()
	last := t.owners[enrollment]
	read := slices.Collect(maps.Keys(t.profiles))
	t.mu.Unlock()
	tried := map[string]bool{}
	verified := false
	try := func(names ...string) bool {
		for _, name := range names {
			if name == "" || tried[name] {
				continue
			}
			tried[name] = true
			pr = t.route(name, fresh)
			if account != "" && !pr.mayHold(account) {
				waits = waits || pr.mayReturn(account, enrollment)
				continue
			}
			if !pr.ok {
				waits = true
				continue
			}
			verified = true
			if _, has := pr.st.Project(enrollment); has {
				t.mu.Lock()
				t.owners[enrollment] = name
				t.mu.Unlock()
				return true
			}
		}
		return false
	}
	if try(last, t.activeProfile(fresh)) {
		return pr, true, false
	}
	if f, err := config.LoadFile(t.cfg.Dir); err != nil {
		waits = true
	} else if try(slices.Sorted(maps.Keys(f.Profiles))...) {
		return pr, true, false
	}
	if try(slices.Sorted(slices.Values(read))...) {
		return pr, true, false
	}
	return profileRoute{}, false, waits || account != "" && !verified
}

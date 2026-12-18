package agents

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type Registry struct {
	all       []Agent
	supported map[string]bool
	upcoming  []string
	starters  []HookStarter

	indexOnce sync.Once
	events    map[string]Event
	renders   map[string]RenderHandler
	offs      map[string]Handler
}

type Event struct {
	Handler Handler
	Agent   Agent
	Flush   bool
}

func (r *Registry) index() {
	r.indexOnce.Do(func() {
		r.events, r.renders, r.offs = map[string]Event{}, map[string]RenderHandler{}, map[string]Handler{}
		for _, a := range r.all {
			for name, h := range a.Events() {
				if other, dup := r.events[name]; dup {
					panic(fmt.Sprintf("agents: %s and %s both handle %q", other.Agent.Name(), a.Name(), name))
				}
				r.events[name] = Event{Handler: h, Agent: a, Flush: slices.Contains(a.FlushAfter(), name)}
			}
			if rd, ok := a.(Renderer); ok {
				maps.Copy(r.renders, rd.Renders())
			}
			if o, ok := a.(OffSwitched); ok {
				maps.Copy(r.offs, o.WhenHooksOff())
			}
		}
	})
}

func (r *Registry) Event(name string) (Event, bool) {
	r.index()
	e, ok := r.events[name]
	return e, ok
}

func New(all ...Agent) *Registry {
	return &Registry{all: all, supported: map[string]bool{}}
}

func (r *Registry) Support(agents ...Agent) *Registry {
	for _, a := range agents {
		r.supported[a.Name()] = true
	}
	return r
}

func (r *Registry) Upcoming(displayNames ...string) *Registry {
	r.upcoming = append(r.upcoming, displayNames...)
	return r
}

func (r *Registry) Starters(s ...HookStarter) *Registry {
	r.starters = append(r.starters, s...)
	return r
}

func (r *Registry) StartedElsewhere(event string, getenv func(string) string) bool {
	e, ok := r.Event(event)
	if !ok {
		return false
	}
	for _, a := range r.all {
		if s, ok := a.(HookStarter); ok && a.Name() != e.Agent.Name() && s.StartedHook(getenv) {
			return true
		}
	}
	return slices.ContainsFunc(r.starters, func(s HookStarter) bool { return s.StartedHook(getenv) })
}

func (r *Registry) UpcomingNames() []string { return slices.Clone(r.upcoming) }

func (r *Registry) All() []Agent { return slices.Clone(r.all) }

func (r *Registry) Supported() []Agent {
	return slices.DeleteFunc(r.All(), func(a Agent) bool { return !r.supported[a.Name()] })
}

func (r *Registry) IsSupported(selection string) bool {
	a, ok := r.Selected(selection)
	return ok && r.supported[a.Name()]
}

func (r *Registry) IsSelectable(selection string) bool {
	a, ok := r.Selected(selection)
	if !ok {
		return false
	}
	_, coachOnly := a.(CoachOnly)
	return r.supported[a.Name()] || coachOnly
}

func (r *Registry) Lookup(name string) (Agent, bool) { return r.Find[Agent](name) }

func (r *Registry) Selected(selection string) (Agent, bool) {
	return first(r.all, func(a Agent) bool { return slices.Contains(Selections(a), selection) })
}

func (r *Registry) Surface(name string) (Surface, Agent, bool) {
	for _, a := range r.all {
		for _, s := range Surfaces(a) {
			if s.Name == name {
				return s, a, true
			}
		}
	}
	return Surface{}, nil, false
}

func (r *Registry) Names() []string { return names(r.all) }

func (r *Registry) Handlers() map[string]Handler {
	r.index()
	out := make(map[string]Handler, len(r.events))
	for name, e := range r.events {
		out[name] = e.Handler
	}
	return out
}

func (r *Registry) FlushesAfter(event string) bool {
	e, ok := r.Event(event)
	return ok && e.Flush
}

func (r *Registry) ForTool(label string) (Agent, bool) {
	return first(r.all, func(a Agent) bool { return Tool(a) == label })
}

func (r *Registry) ConsentForTool(tool string, c hookrun.Consent) bool {
	a, ok := r.ForTool(tool)
	if !ok {
		return false
	}
	consent, ok := a.(ContentConsent)
	return ok && consent.ContentConsented(c)
}

func (r *Registry) Render(event string) (RenderHandler, bool) {
	r.index()
	h, ok := r.renders[event]
	return h, ok
}

func (r *Registry) WhenHooksOff(event string) (Handler, bool) {
	r.index()
	h, ok := r.offs[event]
	return h, ok
}

func (r *Registry) PayloadSession(event string, payload []byte) (hookrun.PayloadSession, bool) {
	if e, ok := r.Event(event); ok {
		if pr, ok := e.Agent.(PayloadReader); ok {
			return pr.PayloadSession(payload)
		}
	}
	return hookrun.ReadPayloadSession(payload)
}

func (r *Registry) EarlyDetach(event string, getenv func(string) string) ([]string, bool) {
	e, ok := r.Event(event)
	if !ok || getenv == nil {
		return nil, false
	}
	if d, ok := e.Agent.(EarlyDetacher); ok {
		return d.EarlyDetach(event, getenv)
	}
	return nil, false
}

func (r *Registry) TimeoutFor(event string) time.Duration {
	if e, ok := r.Event(event); ok {
		if t, ok := e.Agent.(TimeoutProvider); ok {
			return t.TimeoutFor(event)
		}
	}
	return 0
}

func (r *Registry) NameForTool(label string) string {
	if a, ok := r.ForTool(label); ok {
		return a.Name()
	}
	return label
}

func (r *Registry) RelayTargets(selected []string) []string {
	return collect(r.With[RelayExporter](), func(e RelayExporter) (string, bool) {
		return e.Name(), slices.ContainsFunc(Selections(e), func(s string) bool { return slices.Contains(selected, s) })
	})
}

func (r *Registry) Harnesses() []harness.Harness {
	return collect(r.With[Exporting](), func(e Exporting) (harness.Harness, bool) { return e.Harness(), true })
}

func (r *Registry) With[C any]() []C {
	return collect(r.all, func(a Agent) (C, bool) { c, ok := a.(C); return c, ok })
}

func (r *Registry) Find[C any](name string) (C, bool) {
	a, ok := first(r.all, func(a Agent) bool { _, ok := a.(C); return ok && a.Name() == name })
	if !ok {
		var zero C
		return zero, false
	}
	return a.(C), true
}

func collect[T, R any](xs []T, f func(T) (R, bool)) []R {
	var out []R
	for _, x := range xs {
		if r, ok := f(x); ok {
			out = append(out, r)
		}
	}
	return out
}

func first[T any](xs []T, match func(T) bool) (T, bool) {
	if i := slices.IndexFunc(xs, match); i >= 0 {
		return xs[i], true
	}
	var zero T
	return zero, false
}

func names[A interface{ Name() string }](as []A) []string {
	return collect(as, func(a A) (string, bool) { return a.Name(), true })
}

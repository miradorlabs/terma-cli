package agents

import (
	"slices"
	"strings"
)

type SupportLevel string

const (
	SupportFull    SupportLevel = "full"
	SupportPartial SupportLevel = "partial"
	SupportNone    SupportLevel = "none"
)

type CapabilitySupport struct {
	Level SupportLevel `json:"level"`
	Note  string       `json:"note,omitempty"`
}

type AgentSupport struct {
	Name        string            `json:"name"`
	DisplayName string            `json:"display_name"`
	Attribution CapabilitySupport `json:"attribution"`
	Telemetry   CapabilitySupport `json:"telemetry"`
	Support     SupportLevel      `json:"support"`
}

func Overall(caps ...CapabilitySupport) SupportLevel {
	full, present := 0, 0
	for _, c := range caps {
		if c.Level == SupportFull {
			full++
		}
		if c.Level != SupportNone {
			present++
		}
	}
	switch {
	case full == len(caps):
		return SupportFull
	case present == 0:
		return SupportNone
	default:
		return SupportPartial
	}
}

type Covered interface {
	Agent
	Coverage() (attribution, telemetry CapabilitySupport)
}

func (r *Registry) SupportCatalog() []AgentSupport {
	var out []AgentSupport
	for _, a := range r.With[Covered]() {
		attribution, telemetry := a.Coverage()
		out = append(out, AgentSupport{Name: a.Name(), DisplayName: a.DisplayName(), Attribution: attribution,
			Telemetry: telemetry, Support: Overall(attribution, telemetry)})
	}
	return out
}

func (r *Registry) LookupSupport(name string) (AgentSupport, bool) {
	cat := r.SupportCatalog()
	i := slices.IndexFunc(cat, func(a AgentSupport) bool { return a.Name == strings.ToLower(strings.TrimSpace(name)) })
	if i < 0 {
		return AgentSupport{}, false
	}
	return cat[i], true
}

package daemon

import (
	"slices"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
)

type Capture struct {
	Org        config.Policy
	Primary    bool
	Agents     []string
	Harness    string
	Repository config.Repository
}

func CapturePolicy(in Capture) relay.Policy {
	org := in.Org
	pol := relay.Policy{RequireClaim: !in.Primary || !org.Global(), Unadmitted: !org.Admits(in.Repository)}
	pol.IncludePrompts, pol.IncludeToolContent = org.Content()
	if org.CollectsNothing || !org.Global() && in.Harness != "" && !slices.Contains(in.Agents, in.Harness) {
		pol.IncludePrompts, pol.IncludeToolContent = false, false
		pol.Signals = []string{}
	}
	return pol
}

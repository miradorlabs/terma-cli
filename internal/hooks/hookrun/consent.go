package hookrun

import (
	"github.com/miradorlabs/terma-cli/internal/config"
)

type Consent struct {
	Agents []string
	Global bool
}

func (e Env) Consent(r *Repo) Consent {
	return Consent{Agents: e.Agents, Global: e.PolicyFor(r).Global()}
}

func ConsentFor(configDir string, global bool) Consent {
	c := Consent{Global: global}
	if cfg, err := config.Load(configDir, "", config.Overrides{}); err == nil {
		c.Agents = cfg.Harnesses
	}
	return c
}

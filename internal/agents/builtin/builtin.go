package builtin

import (
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/antigravity"
	"github.com/miradorlabs/terma-cli/internal/agents/claude"
	"github.com/miradorlabs/terma-cli/internal/agents/codex"
	"github.com/miradorlabs/terma-cli/internal/agents/copilot"
	"github.com/miradorlabs/terma-cli/internal/agents/cursor"
	"github.com/miradorlabs/terma-cli/internal/agents/dsh"
	"github.com/miradorlabs/terma-cli/internal/agents/gemini"
	"github.com/miradorlabs/terma-cli/internal/agents/grok"
	"github.com/miradorlabs/terma-cli/internal/agents/hermes"
	"github.com/miradorlabs/terma-cli/internal/agents/muse"
	"github.com/miradorlabs/terma-cli/internal/agents/omp"
	"github.com/miradorlabs/terma-cli/internal/agents/opencode"
	"github.com/miradorlabs/terma-cli/internal/agents/pi"
)

func Agents(configDir string) *agents.Registry { return AgentsOn(configDir, runtime.GOOS) }

func AgentsOn(configDir, goos string) *agents.Registry {
	claudeCode, codexCLI := claude.Agent{ConfigDir: configDir}, codex.Agent{ConfigDir: configDir}
	githubCopilot, ompAgent, agy := copilot.Agent{ConfigDir: configDir}, omp.Agent{ConfigDir: configDir}, antigravity.Agent{ConfigDir: configDir}
	grokBuild, openCode, piAgent := grok.Agent{ConfigDir: configDir}, opencode.Agent{ConfigDir: configDir}, pi.Agent{}
	museCode := muse.Agent{ConfigDir: configDir}
	supported := []agents.Agent{claudeCode, codexCLI, githubCopilot, ompAgent}
	if goos != "windows" {
		supported = append(supported, agy, grokBuild, openCode, piAgent, museCode)
	}
	return agents.New(
		claudeCode,
		cursor.Agent{},
		codexCLI,
		githubCopilot,
		openCode,
		ompAgent,
		piAgent,
		hermes.Agent{},
		gemini.Agent{},
		dsh.Agent{},
		agy,
		grokBuild,
		museCode,
	).Support(supported...)
}

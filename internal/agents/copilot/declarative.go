package copilot

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
)

var launcherFiles = []struct {
	shell, target, format, note string
}{
	{"zsh", "~/.zshrc", "sh", ""},
	{"bash", "~/.bashrc", "sh", "make sure ~/.bash_profile, ~/.bash_login or ~/.profile sources ~/.bashrc, or add the block through Home Manager's programs.bash.initExtra"},
	{"fish", "~/.config/fish/conf.d/terma.fish", "fish", ""},
}

func (Agent) DeclarativeConfig(req agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	own, err := ownEntriesFor(hookmgr.UserHookCommand(req.Terma), false)
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	hooks, err := hookmgr.RenderEventHooks(hookmgr.HooksFile{Path: hooksFile, Defaults: hooksDefaults()}, own)
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	files := []agents.DeclarativeFile{{Target: "~/.copilot/hooks/" + hooksFile, Format: "json", Content: string(hooks)}}
	for _, f := range launcherFiles {
		if req.Shell != "" && req.Shell != f.shell {
			continue
		}
		files = append(files, agents.DeclarativeFile{Target: f.target, Format: f.format, Merge: true,
			Content: shellrc.RC{Shell: f.shell}.LauncherBlock(command), Note: f.note})
	}
	return agents.DeclarativeConfig{
		Agent: name,
		Files: files,
		Notes: []string{"VS Code's Copilot settings.json holds the local relay's token, so leave it writable for terma setup to manage"},
	}, nil
}

var _ agents.Declarative = Agent{}

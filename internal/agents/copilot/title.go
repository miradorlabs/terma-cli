package copilot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const sourceCopilotWorkspace = "copilot_workspace"

const workspaceMaxBytes = 1 << 20

var copilotTitleStateDir = hookrun.AgentStateDir(name, "titles")

func captureTitle(ctx context.Context, e hookrun.Env, r *hookrun.Repo, sessionID string) {
	if !titleConsented(e.Consent(r)) {
		return
	}
	var matches func(string) bool
	if e.Routing != nil {
		turns := e.Turns(ctx)
		matches = func(cwd string) bool { return turns.Exclusive(r, cwd) }
	}
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: name, semconv.TermaEvidenceSourceKey: sourceCopilotWorkspace}
	hookrun.SpoolTitle(e, r, copilotTitleStateDir, sessionID, attrs, func() (string, bool, error) {
		return readSessionName(sessionID, matches)
	})
}

func readSessionName(sessionID string, matches func(string) bool) (title string, found bool, err error) {
	home, err := copilotHome()
	if err != nil {
		return "", false, err
	}
	path := filepath.Join(home, "session-state", sessionID, "workspace.yaml")
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if info.Size() > workspaceMaxBytes {
		return "", false, fmt.Errorf("%s is %d bytes, over the %d read", path, info.Size(), workspaceMaxBytes)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false, err
	}
	var w struct {
		ID   string `yaml:"id"`
		Cwd  string `yaml:"cwd"`
		Name string `yaml:"name"`
	}
	if err := yaml.Unmarshal(b, &w); err != nil {
		return "", false, err
	}
	if (w.ID != "" && w.ID != sessionID) || (matches != nil && !matches(w.Cwd)) {
		return "", false, nil
	}
	title = strings.TrimSpace(w.Name)
	return title, title != "", nil
}

func titleConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, name)
}

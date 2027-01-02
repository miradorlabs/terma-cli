package history

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestALinkedSessionsFolderIsRead(t *testing.T) {
	roots := map[string][]string{
		"claude": {".claude", "projects"}, "codex": {".codex", "sessions"}, "copilot": {".copilot", "session-state"}, "grok": {".grok", "sessions"},
	}
	_, srcs := historySources(t)
	for _, src := range srcs {
		rel, ok := roots[src.Name()]
		if !ok {
			continue
		}
		t.Run(src.Name(), func(t *testing.T) {
			e := newConfEnv(t, src, conformanceDrivers()[src.Name()])
			e.drv.session(e, "LR", e.repoA)
			whole := recordBytes(e.upload(conformanceRoutingState(e.now), []string{src.Name()}))
			root, moved := filepath.Join(append([]string{e.home}, rel...)...), filepath.Join(e.home, "moved")
			if err := os.Rename(root, moved); err != nil {
				t.Fatal(err)
			}
			if !e.symlink(moved, root) {
				t.Skip("no symlinks here")
			}
			if !e.symlink(moved, filepath.Join(moved, "loop")) || !e.symlink(root, filepath.Join(moved, "back")) {
				t.Skip("no symlinks here")
			}
			e.stateDir = t.TempDir()
			if got := recordBytes(e.upload(conformanceRoutingState(e.now), []string{src.Name()})); len(whole) == 0 || !slices.Equal(got, whole) {
				t.Errorf("sent %d records through the link, want the same %d", len(got), len(whole))
			}

			if err := os.Remove(root); err != nil {
				t.Fatal(err)
			}
			e.symlink(root, root)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			files, err := src.DiscoverHistory(ctx, agents.HistoryDiscoverOptions{Now: e.now})
			if err == nil && !slices.ContainsFunc(files, func(f agents.HistoryFile) bool { return f.CompanionReadError != "" }) {
				t.Errorf("a folder linked to itself is read as %d sessions and no error", len(files))
			}
		})
	}
}

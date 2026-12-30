package omp

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

// The extension terma writes into omp's agent directory, named apart from Pi's, which a
// PI_CODING_AGENT_DIR both read would share; and the files an earlier terma wrote there: an
// extension that exported spans itself, and a hook that set the exporter.
var (
	extensionPath = filepath.Join("extensions", "terma-omp.ts")
	legacyPaths   = []string{filepath.Join("extensions", "terma-relay.ts"), filepath.Join("hooks", "pre", "terma.ts")}
)

// ConfigureRelay refuses an omp too old to keep the relay's token from its tools. Otherwise
// it writes the extension that reports sessions and file edits (it exports nothing itself),
// then points omp's native exporter at the local relay through its .env. The extension goes
// first: without its claims the relay holds omp's spans and drops them.
func (a Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	if why, old := tooOld(ctx); old {
		return agents.RelayResult{}, errors.New(why)
	}
	dir, err := ompAgentDir()
	if err != nil {
		return agents.RelayResult{}, err
	}
	ext, err := writeExtension(filepath.Join(dir, extensionPath), cfg.HookCommand, cfg.Endpoint)
	if err != nil {
		return agents.RelayResult{}, err
	}
	result, err := relayexport.Native(a.Harness(), cfg)
	if err != nil {
		return result, err
	}
	if path, err := a.Harness().ConfigPath(); err == nil {
		result.Paths = append(result.Paths, path)
	}
	result.Paths = append(result.Paths, ext)
	removed, err := removeOwn(dir, legacyPaths)
	result.Paths = append(result.Paths, removed...)
	return result, err
}

// UnconfigureRelay restores omp's .env and removes terma's extension when it is this setup's.
// The extension names no token, so the .env setup writes with it says whose it is: that goes
// last, for a run that fails halfway to find it again.
func (a Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	dir, err := ompAgentDir()
	if err != nil {
		return agents.RelayResult{}, err
	}
	const byHand = "take its OTEL_* lines out"
	owned, err := relayexport.Holds(filepath.Join(dir, envFileName), token)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return agents.RelayResult{}, err
	}
	if !owned {
		result, err := relayexport.Unnative(a.Harness(), token, byHand)
		if err != nil {
			return result, err
		}
		// 0.3.0 and 0.3.1 wrote an extension that holds the token itself, and no .env.
		for _, rel := range append([]string{extensionPath}, legacyPaths...) {
			one, err := relayexport.RemoveOwn(filepath.Join(dir, rel), token)
			if err != nil {
				return result, err
			}
			result.Paths = append(result.Paths, one.Paths...)
			result.Notes = append(result.Notes, one.Notes...)
			result.Left = result.Left || one.Left
		}
		return result, nil
	}
	var removed, notes []string
	for _, rel := range append([]string{extensionPath}, legacyPaths...) {
		if link, linked := relayexport.LinkedFolder(filepath.Join(dir, filepath.Dir(rel))); linked {
			if note := relayexport.LeaveLinked(link); !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
			continue
		}
		one, err := removeOwn(dir, []string{rel})
		if err != nil {
			return agents.RelayResult{Paths: removed}, err
		}
		removed = append(removed, one...)
		if note, err := relayexport.LeaveChanged(filepath.Join(dir, rel), "delete it"); err != nil {
			return agents.RelayResult{Paths: removed}, err
		} else if note != "" {
			notes = append(notes, note)
		}
	}
	result, err := relayexport.Unnative(a.Harness(), token, byHand)
	result.Paths, result.Notes = append(result.Paths, removed...), append(result.Notes, notes...)
	return result, err
}

// RelayFiles are the files that hold a relay's token: its .env, and before 0.3.2 its extension.
func (a Agent) RelayFiles(token string) (ours, others []string) {
	paths := harness.JournaledPaths(a.ConfigDir, name)
	if dir, err := ompAgentDir(); err == nil {
		for _, rel := range append([]string{envFileName, extensionPath}, legacyPaths...) {
			paths = append(paths, filepath.Join(dir, rel))
		}
	}
	return relayexport.Files(token, paths...)
}

// HomeVariable names the folder of the settings at path.
func (Agent) HomeVariable(path string) (name, value string) {
	return envAgentDir, filepath.Dir(path)
}

// RelayPointed reports whether omp's .env points its exporter at the relay at addr, with no
// shell export that omp reads ahead of the .env taking the export elsewhere or switching it
// off, and terma's extension in place to claim the sessions it exports. It is unknown where
// omp is not on the PATH, as Copilot's is where no VS Code runs it: nothing exports.
func (a Agent) RelayPointed(addr string) (bool, bool) {
	if !(exporter{}).Detect(context.Background()).Found {
		return false, false
	}
	if !relayexport.NativePointed(a.Harness(), addr) {
		return false, true
	}
	if _, _, problem := a.RelayProblem(addr); problem {
		return false, true
	}
	st, err := a.Harness().Status()
	return err == nil && !slices.ContainsFunc(st.Conflicts, func(c harness.Conflict) bool { return !c.Advisory }), true
}

// RelayProblem reports an omp too old to be pointed at the relay, or terma's extension missing
// from omp's agent directory or not the hooks-only file this terma writes for the relay at
// addr: without its claims the relay holds omp's spans and drops them, and without the
// relay's address it asks OMP for no content. An omp not on the PATH has none.
func (Agent) RelayProblem(addr string) (detail, fix string, problem bool) {
	if !(exporter{}).Detect(context.Background()).Found {
		return "", "", false
	}
	if why, old := tooOld(context.Background()); old {
		return why, "upgrade OMP, then run terma setup", true
	}
	dir, err := ompAgentDir()
	if err != nil {
		return "", "", false
	}
	path := filepath.Join(dir, extensionPath)
	if extensionCurrent(path, addr) {
		return "", "", false
	}
	return "OMP's terma extension " + path + " is missing or not this terma's, so no hook claims OMP's sessions and the relay drops their telemetry", "terma setup", true
}

// RelayTokenCurrent reports whether omp's .env presents token, the relay's, which leads the
// path of the endpoint every signal shares; known is false where the .env names none.
func (a Agent) RelayTokenCurrent(token string) (tokenMatches, known bool) {
	st, err := a.Harness().Status()
	if err != nil || !st.Connected {
		return false, false
	}
	u, err := url.Parse(st.Endpoint)
	if err != nil {
		return false, false
	}
	return strings.Trim(u.Path, "/") == token, true
}

// removeOwn deletes the files under dir among rels that are as terma wrote them; one of the
// developer's own by the same name stays.
func removeOwn(dir string, rels []string) ([]string, error) {
	var removed []string
	for _, rel := range rels {
		path := filepath.Join(dir, rel)
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return removed, err
		}
		if !relayexport.Generated(data) {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return removed, err
		}
		removed = append(removed, path)
	}
	return removed, nil
}

var (
	_ agents.RelayExporter     = Agent{}
	_ agents.RelayChecker      = Agent{}
	_ agents.RelayTokenChecker = Agent{}
)

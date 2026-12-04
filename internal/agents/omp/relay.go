package omp

import (
	"bytes"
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
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

var (
	extensionPath = filepath.Join("extensions", "terma-omp.ts")
	legacyPaths   = []string{filepath.Join("extensions", "terma-relay.ts"), filepath.Join("hooks", "pre", "terma.ts")}
)

func (a Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	if why, old := tooOld(ctx); old {
		return agents.RelayResult{}, errors.New(why)
	}
	dir, err := ompAgentDir()
	if err != nil {
		return agents.RelayResult{}, err
	}
	var ro readOnlySet
	ext, extErr := writeExtension(filepath.Join(dir, extensionPath), cfg.HookCommand, cfg.Endpoint)
	if err := ro.keep(extErr); err != nil {
		return agents.RelayResult{}, err
	}
	result, nativeErr := relayexport.Native(a.Harness(), cfg)
	if err := ro.keep(nativeErr); err != nil {
		return result, err
	}
	if path, err := a.Harness().ConfigPath(); err == nil && nativeErr == nil {
		result.Paths = append(result.Paths, path)
	}
	if extErr == nil {
		result.Paths = append(result.Paths, ext)
	}
	removed, err := removeOwn(dir, legacyPaths)
	result.Paths = append(result.Paths, removed...)
	if err := ro.keep(err); err != nil {
		return result, err
	}
	return result, ro.err()
}

func (a Agent) UnconfigureRelay(context.Context, string) (agents.RelayResult, error) {
	dir, err := ompAgentDir()
	if err != nil {
		return agents.RelayResult{}, err
	}
	var ro readOnlySet
	result, err := relayexport.Unnative(a.Harness())
	if err := ro.keep(err); err != nil {
		return result, err
	}
	removed, err := removeOwn(dir, append([]string{extensionPath}, legacyPaths...))
	result.Paths = append(result.Paths, removed...)
	if err := ro.keep(err); err != nil {
		return result, err
	}
	return result, ro.err()
}

type readOnlySet []error

func (s *readOnlySet) keep(err error) error {
	if _, ok := config.ReadOnlyErrors(err); ok {
		*s = append(*s, err)
		return nil
	}
	return err
}

func (s readOnlySet) err() error { return errors.Join(s...) }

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
	return extensionProblem(filepath.Join(dir, extensionPath), addr, true)
}

func extensionProblem(path, addr string, checkAddr bool) (detail, fix string, problem bool) {
	cfg, current := extensionInstalled(path)
	if !current || (checkAddr && cfg.Relay != "http://"+addr) {
		return "OMP's terma extension " + path + " is missing or not this terma's, so no hook claims OMP's sessions and the relay drops their telemetry", "terma setup", true
	}
	if bin := cfg.HookCommand[0]; procinfo.IsNixStorePath(bin) {
		return "OMP's terma extension runs terma from a Nix store path that garbage collection can remove (" + output.TildePath(bin) + ")", nixStoreFix, true
	} else if !procinfo.Runnable(bin) {
		return "OMP's terma extension runs a missing or non-executable terma binary (" + output.TildePath(bin) + ")", "terma setup", true
	}
	return "", "", false
}

const nixStoreFix = "install terma into your Nix profile or Home Manager configuration, then run terma setup"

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

func removeOwn(dir string, rels []string) ([]string, error) {
	var removed []string
	var ro readOnlySet
	for _, rel := range rels {
		path := filepath.Join(dir, rel)
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var deleted bool
		err := relayexport.WithTemplateLock(path, func() error {
			data, err := os.ReadFile(path)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !bytes.HasPrefix(data, []byte("// Terma ")) {
				return nil
			}
			if err := config.RemoveExternalFile(path); err != nil {
				return err
			}
			deleted = true
			return nil
		})
		if err := ro.keep(err); err != nil {
			return removed, errors.Join(append(ro, err)...)
		}
		if deleted {
			removed = append(removed, path)
		}
	}
	return removed, ro.err()
}

func (Agent) HookPluginInstalled() bool {
	dir, err := ompAgentDir()
	if err != nil {
		return false
	}
	_, _, problem := extensionProblem(filepath.Join(dir, extensionPath), "", false)
	return !problem
}

var (
	_ agents.HookPlugin        = Agent{}
	_ agents.RelayExporter     = Agent{}
	_ agents.RelayChecker      = Agent{}
	_ agents.RelayTokenChecker = Agent{}
)

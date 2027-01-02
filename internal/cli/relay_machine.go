package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

type relayReport struct {
	ok         func(label, what string)
	warn       func(label, what string)
	then       func(step string)
	detail     io.Writer
	teardown   bool
	relayMoved bool
}

func (app *App) connectMachineRelay(ctx context.Context, agents []string, relayService string, scoped bool, r relayReport) error {
	targets := app.agents.RelayTargets(slices.DeleteFunc(slices.Clone(agents), func(n string) bool { return !app.agents.IsSupported(n) }))
	homes, err := app.readSetupRecords()
	if err != nil {
		return err
	}
	if !scoped {
		if err := app.releaseDeselected(ctx, targets, r); err != nil {
			return err
		}
	}
	if len(agents) == 0 {
		return nil
	}
	if err := app.recordSetup(homes); err != nil {
		return fmt.Errorf("record the agents' folders: %w", err)
	}
	dir, err := daemon.Dir(app.stateDir)
	if err != nil {
		return err
	}
	unusable := app.relayTokenUnusable()
	token, err := app.ensureRelayToken()
	if err != nil {
		return err
	}
	if unusable {
		daemon.Stop(dir)
	}
	damaged := daemon.AddrDamaged(dir)
	if damaged {
		if err := app.moveRelay(claim.DefaultAddr); err != nil {
			return err
		}
		r.warn("Relay", "its saved address was damaged, so it is back on "+claim.DefaultAddr)
	}
	addr := daemon.Addr(dir)
	point := func(names []string) error {
		return app.pointAgentsAtRelay(ctx, names, addr, token, func(agent, detail string) {
			r.ok(agent, "sends to the local relay"+detail)
		}, r.then, r.warn)
	}
	if scoped && (unusable || damaged) {
		cfg, err := app.loadConfig()
		if err != nil {
			return err
		}
		for _, name := range app.agents.RelayTargets(slices.DeleteFunc(slices.Clone(cfg.Harnesses), func(n string) bool {
			return !app.agents.IsSupported(n) || slices.Contains(targets, n)
		})) {
			if err := point([]string{name}); err != nil {
				r.warn(strings.Join(app.adapterDisplayNames([]string{name}), ""), fmt.Sprintf("does not have the relay's new address or token (%v): fix that, then run `terma setup` again", err))
			}
		}
	}
	if unusable || damaged || r.relayMoved {
		current, keys := app.agentHome()
		for _, other := range otherAgentHomes(homes, current, keys) {
			r.then("Agents that run with " + other + " still have the relay's old address or token: run `terma setup` with the same environment.")
		}
	}
	if err := point(targets); err != nil {
		return err
	}
	env := ""
	if cfg, err := app.loadConfig(); err == nil {
		env = cfg.Environment
	}
	app.ensureRelay(ctx, relayService, env, func(warn bool, what string) {
		if warn {
			r.warn("Relay", what)
		} else {
			r.ok("Relay", what)
		}
	})
	return nil
}

func (app *App) relayTokenUnusable() bool {
	token, _ := daemon.Token(app.stateDir)
	return !wholeRelayToken(token) && claim.Enabled(app.stateDir)
}

func (app *App) releaseDeselected(ctx context.Context, targets []string, r relayReport) error {
	token, _ := daemon.Token(app.stateDir)
	if token == "" {
		token = daemon.RetiredToken(app.stateDir)
	}
	for _, e := range app.agents.With[agents.RelayExporter]() {
		if slices.Contains(targets, e.Name()) {
			continue
		}
		result, err := e.UnconfigureRelay(ctx, token)
		ros, readOnly := config.ReadOnlyErrors(err)
		if err != nil && (!readOnly || r.warn == nil) {
			return fmt.Errorf("%s: stop sending to the relay: %w", e.DisplayName(), err)
		}
		removed := nonEmpty(result.Paths)
		for _, ro := range ros {
			removed = slices.DeleteFunc(removed, func(p string) bool { return p == ro.Path })
			r.warn(e.DisplayName(), readOnlyRemoveHint(ro.Path, r.teardown))
		}
		if len(removed) > 0 {
			r.ok(e.DisplayName(), "no longer sends to the local relay ("+strings.Join(tildePaths(removed), ", ")+")")
		}
		for _, note := range result.Notes {
			r.then(note)
		}
	}
	return nil
}

func checkRelayAddr(addr string) error {
	if err := daemon.CheckAddr(addr); err != nil {
		return fmt.Errorf("--relay-addr %q: %w", addr, err)
	}
	return nil
}

func (app *App) relayMoves(addr string) bool {
	return claim.Enabled(app.stateDir) && daemon.Addr(claim.Dir(app.stateDir)) != addr
}

func (app *App) moveRelay(addr string) error {
	if err := checkRelayAddr(addr); err != nil {
		return err
	}
	dir, err := daemon.Dir(app.stateDir)
	if err != nil {
		return err
	}
	if err := config.WriteFileAtomic(filepath.Join(dir, daemon.AddrFile), []byte(addr+"\n"), 0o600); err != nil {
		return err
	}
	daemon.Stop(dir)
	_ = os.Remove(filepath.Join(dir, daemon.ErrorFile))
	return nil
}

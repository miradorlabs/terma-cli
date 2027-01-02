package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

func (app *App) termaHookCommand() []string {
	if exe, err := app.hookExecutable(); err == nil {
		return []string{exe, "hook"}
	}
	return []string{"terma", "hook"}
}

func (app *App) newRelaySetupCommand() *cobra.Command {
	var addr, agents string
	var noStart bool
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Point the agents' global exporters at the local relay",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			dir, err := daemon.Dir(app.stateDir)
			if err != nil {
				return err
			}
			token, err := app.ensureRelayToken()
			if err != nil {
				return err
			}
			if addr == "" {
				addr = daemon.Addr(dir)
			} else if err := checkRelayAddr(addr); err != nil {
				return err
			}
			if err := config.WriteFileAtomic(filepath.Join(dir, daemon.AddrFile), []byte(addr+"\n"), 0o600); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			err = app.pointAgentsAtRelay(cmd.Context(), splitCommas(agents), addr, token, func(agent, detail string) {
				fmt.Fprintf(out, "%s exports to the relay at %s%s.\n", agent, addr, detail)
			}, func(note string) { fmt.Fprintln(out, note) }, func(agent, what string) {
				fmt.Fprintf(out, "! %s: %s\n", agent, what)
			})
			if err != nil {
				return err
			}
			fmt.Fprintln(out, "Hooks in the repositories your project collects claim their sessions; nothing else is forwarded.")
			daemon.Stop(dir)
			if noStart {
				return nil
			}
			if _, ok := daemon.ServiceInstalled(app.stateDir); !ok || daemon.RestartService(cmd.Context(), app.stateDir) != nil {
				daemon.Spawn(app.stateDir, app.version)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&addr, "addr", "", "the loopback address the relay listens on (default "+claim.DefaultAddr+")")
	cmd.Flags().StringVar(&agents, "harness", strings.Join(app.agents.RelayTargets(app.availableAgentNames()), ","), "the agents to point at the relay")
	cmd.Flags().BoolVar(&noStart, "no-start", false, "do not start the relay now (the next hook that claims a session will)")
	return cmd
}

func (app *App) tooOldToConnect(ctx context.Context, selected []string) error {
	for _, name := range selected {
		agent, _ := app.agents.Selected(name)
		if a, ok := agent.(agents.MinimumVersioned); ok {
			if err := a.TooOld(ctx); err != nil {
				return fmt.Errorf("%s: %w", a.DisplayName(), err)
			}
		}
	}
	return nil
}

func (app *App) pointAgentsAtRelay(ctx context.Context, selected []string, addr, token string, done func(agent, detail string), note func(string), warn func(agent, what string)) error {
	cfg := agents.RelayConfig{Endpoint: "http://" + addr, Token: token, HookCommand: app.termaHookCommand()}
	for _, name := range selected {
		integration, ok := app.agents.Find[agents.RelayExporter](name)
		if !ok {
			return fmt.Errorf("unknown relay exporter %q (choose %v)", name, app.agents.RelayTargets(app.agents.Names()))
		}
		result, err := integration.ConfigureRelay(ctx, cfg)
		if foreign, ok := errors.AsType[*agents.ForeignFileError](err); ok && warn != nil {
			warn(integration.DisplayName(), foreignFileHint(foreign.Path))
			continue
		}
		ros, readOnly := config.ReadOnlyErrors(err)
		if err != nil && (!readOnly || warn == nil) {
			return fmt.Errorf("%s: %w", integration.DisplayName(), err)
		}
		written := nonEmpty(result.Paths)
		for _, ro := range ros {
			written = slices.DeleteFunc(written, func(p string) bool { return p == ro.Path })
		}
		paths := tildePaths(written)
		switch {
		case readOnly:
			for i, ro := range ros {
				what := app.readOnlyAgentHint(integration, ro.Path, addr)
				if i == 0 && len(paths) > 0 {
					what = "updated " + strings.Join(paths, ", ") + ", but " + what
				}
				warn(integration.DisplayName(), what)
			}
		case !result.Pending:
			detail := ""
			if len(paths) > 0 {
				detail = " (" + strings.Join(paths, ", ") + ")"
			}
			done(integration.DisplayName(), detail)
		}
		for _, text := range result.Notes {
			note(text)
		}
	}
	return nil
}

const relayTokenBytes = 24

func wholeRelayToken(token string) bool {
	raw, err := hex.DecodeString(token)
	return err == nil && len(raw) == relayTokenBytes
}

func (app *App) ensureRelayToken() (string, error) {
	if token, err := daemon.Token(app.stateDir); err == nil && wholeRelayToken(token) {
		return token, nil
	}
	if cfg, err := app.loadConfig(); err == nil {
		account, authURL := daemon.Identity(cfg)
		if token, ok := daemon.ReviveToken(app.stateDir, account, authURL); ok && wholeRelayToken(token) {
			return token, nil
		}
	}
	path := claim.TokenPath(app.stateDir)
	b := make([]byte, relayTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	return token, config.WriteFileAtomic(path, []byte(token+"\n"), 0o600)
}

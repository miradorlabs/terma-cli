package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
)

type agentRestore struct {
	app     *App
	out     io.Writer
	warned  map[string]bool
	said    map[string]bool
	visited map[string]bool
}

func (app *App) newAgentRestore(out io.Writer) *agentRestore {
	return &agentRestore{app: app, out: out, warned: map[string]bool{}, said: map[string]bool{}, visited: map[string]bool{}}
}

func (r *agentRestore) warn(label, what string) {
	if !r.warned[what] {
		r.warned[what] = true
		fmt.Fprintf(r.out, "! %s: %s\n", label, what)
	}
}

func (r *agentRestore) then(step string) {
	if !r.said[step] {
		r.said[step] = true
		fmt.Fprintln(r.out, step)
	}
}

func (r *agentRestore) readOnly(label string, err error) bool {
	ros, ok := config.ReadOnlyErrors(err)
	for _, ro := range ros {
		r.warn(label, readOnlyRemoveHint(ro.Path, true))
	}
	return ok
}

func (r *agentRestore) run(ctx context.Context) error {
	reg := r.app.agents
	for _, h := range reg.Harnesses() {
		if path, err := h.ConfigPath(); err == nil {
			r.visited[path] = true
		}
	}
	if err := r.app.releaseDeselected(ctx, nil, relayReport{
		ok:       func(label, what string) { fmt.Fprintf(r.out, "%s %s.\n", label, what) },
		warn:     r.warn,
		then:     r.then,
		teardown: true,
	}); err != nil {
		return err
	}
	for _, s := range reg.With[agents.StatusLiner]() {
		restored, err := s.RemoveStatusLine()
		switch {
		case r.readOnly(s.DisplayName()+" status line", err):
		case err != nil:
			return fmt.Errorf("restore %s status line: %w", s.DisplayName(), err)
		case restored:
			fmt.Fprintf(r.out, "Restored the %s status line.\n", s.DisplayName())
		}
	}
	for _, n := range reg.With[agents.Notifier]() {
		restored, err := n.RemoveNotifier()
		switch {
		case r.readOnly(n.DisplayName()+" notifier", err):
		case err != nil:
			return fmt.Errorf("restore %s notifier: %w", n.DisplayName(), err)
		case restored:
			fmt.Fprintf(r.out, "Restored the %s notifier.\n", n.DisplayName())
		}
	}
	ro, err := r.app.globalMode().Remove(func(what string) { fmt.Fprintln(r.out, strings.TrimSpace(what)) })
	for _, h := range ro {
		r.warn(h.Display, readOnlyRemoveHint(h.Path, true))
	}
	if err != nil {
		return fmt.Errorf("restore machine-wide hooks: %w", err)
	}
	return nil
}

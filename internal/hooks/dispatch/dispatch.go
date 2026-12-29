package dispatch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var gitHookEvents = map[string]agents.Event{
	"prepare-commit-msg": {Handler: hookrun.PrepareCommitMsg},
	"post-commit":        {Handler: hookrun.PostCommit, Flush: true},
	"pre-push":           {Handler: hookrun.PrePush},
}

func IsGitHookEvent(event string) bool {
	_, ok := gitHookEvents[event]
	return ok
}

type Request struct {
	Event           string
	Args            []string
	Stdin           io.Reader
	Stdout, Stderr  io.Writer
	Version         string
	Debug, HooksOff bool
	Cwd             string
	Getenv          func(string) string
}

type Deps struct {
	ConfigDir, StateDir string
	Agents              *agents.Registry
	Profile             func() Profile
	SignInInterrupted   func(profile string) bool
	Spool               func() *spool.Spool
	ClaimedRouted       func(cwd string, routing *hookrun.Routing)
	Flush               func()
	AwaitPush           func(path string)
	Detach              func(dir string, args ...string)
	HistoryDone         func(account, profile, enrollment, source, sessionID string) (map[string]int64, bool)
}

type Profile struct {
	Agents    []string
	Routing   *hookrun.Routing
	Account   string
	ServerKey bool
}

const maxPayload = 4 << 20

const handlerTimeout = 5 * time.Second

func Run(ctx context.Context, d Deps, r Request) int {
	r.HooksOff = r.HooksOff || !claim.Enabled(d.StateDir)
	if e, ok := gitHookEvents[r.Event]; ok {
		run(ctx, d, r, e.Handler, e.Flush, "")
		return 0
	}
	if render, ok := d.Agents.Render(r.Event); ok {
		p := d.Profile()
		if p.Routing == nil {
			p.Routing = hookrun.NewRouting("", nil)
		}
		env := hookrun.Env{Now: time.Now(), Cwd: r.Cwd, Args: r.Args, Stdin: r.Stdin, Stdout: r.Stdout, Stderr: r.Stderr,
			ConfigDir: d.ConfigDir, StateDir: d.StateDir, Version: r.Version, Debug: r.Debug, Flush: d.Flush, Policy: config.NoPolicy("", ""),
			Routing: p.Routing, Account: p.Account, ServerKey: p.ServerKey}
		if !r.HooksOff {
			env.Spool = bound(d.Spool(), p)
		}
		return render(ctx, env)
	}
	if r.Getenv != nil && d.Agents.StartedElsewhere(r.Event, r.Getenv) {
		if r.Debug {
			fmt.Fprintf(r.Stderr, "terma hook: %s stands down: another harness started this hook\n", r.Event)
		}
		return 0
	}
	if r.HooksOff {
		if off, ok := d.Agents.WhenHooksOff(r.Event); ok {
			_ = off(ctx, hookrun.Env{Now: time.Now(), Args: r.Args, Stdout: r.Stdout, Stderr: r.Stderr, ConfigDir: d.ConfigDir, StateDir: d.StateDir, Debug: r.Debug})
		}
		return 0
	}
	e, ok := d.Agents.Event(r.Event)
	if !ok {
		fmt.Fprintf(r.Stderr, "terma hook: unknown event %q (ignored)\n", r.Event)
		return 0
	}
	if args, detach := d.Agents.EarlyDetach(r.Event, r.Getenv); detach {
		if home, err := os.UserHomeDir(); err == nil && d.Detach != nil && len(args) > 0 {
			d.Detach(home, args...)
		}
		return 0
	}
	return run(ctx, d, r, e.Handler, e.Flush, agents.Tool(e.Agent))
}

func run(ctx context.Context, d Deps, r Request, handler agents.Handler, flush bool, tool string) int {
	if r.HooksOff {
		return 0
	}
	p := d.Profile()
	if p.Routing == nil {
		p.Routing = hookrun.NewRouting("", nil)
	}
	if r.Cwd == "" {
		return 0
	}
	payload := &boundedBuffer{max: maxPayload}
	claimed, claimedIn, flushed := false, r.Cwd, false
	env := hookrun.Env{
		Now:       time.Now(),
		Cwd:       r.Cwd,
		Args:      r.Args,
		Stdin:     io.TeeReader(r.Stdin, payload),
		OnClaim:   func(root string) { claimed, claimedIn = true, root },
		Flush:     func() { flushed = true; d.Flush() },
		AwaitPush: d.AwaitPush,
		Getenv:    r.Getenv,
		Detach:    d.Detach,
		Stdout:    r.Stdout,
		Stderr:    r.Stderr,
		ConfigDir: d.ConfigDir,
		StateDir:  d.StateDir,
		Version:   r.Version,
		Debug:     r.Debug,
		Spool:     bound(d.Spool(), p),
		Policy:    config.NoPolicy("", ""),
		Agents:    p.Agents,
		Routing:   p.Routing,
		Account:   p.Account,
		ServerKey: p.ServerKey,
	}
	if d.SignInInterrupted != nil {
		env.SignInInterrupted = func() bool { return !p.ServerKey && d.SignInInterrupted(p.Routing.Profile) }
	}
	if d.HistoryDone != nil {
		account := p.Account
		if p.ServerKey {
			account = sendas.NoPersonLane
		}
		env.HistoryDone = func(enrollment, source, sessionID string) (map[string]int64, bool) {
			return d.HistoryDone(account, p.Routing.Profile, enrollment, source, sessionID)
		}
	}
	timeout := handlerTimeout
	if d.Agents != nil {
		env.ConsentForTool = d.Agents.ConsentForTool
		timeout = cmp.Or(d.Agents.TimeoutFor(r.Event), handlerTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := handler(ctx, env); errors.Is(err, hookrun.ErrPlacementFailed) {
		return 1
	}
	if !claimed && tool != "" {
		if s, ok := d.Agents.PayloadSession(r.Event, payload.Bytes()); ok {
			claimed, claimedIn = hookrun.ClaimFromPayload(ctx, env, s, tool), cmp.Or(s.Cwd, r.Cwd)
		}
	}
	if tool != "" && p.Routing.Missed() {
		env.CountLost(nil, sendas.LostSignedOut, 1)
	}
	if claimed && d.ClaimedRouted != nil {
		d.ClaimedRouted(claimedIn, p.Routing)
	}
	if flush && env.Spool != nil && !flushed {
		d.Flush()
	}
	return 0
}

type boundedBuffer struct {
	buf []byte
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.max - len(b.buf); room > 0 {
		b.buf = append(b.buf, p[:min(len(p), room)]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) Bytes() []byte { return b.buf }

func bound(s *spool.Spool, p Profile) *spool.Spool {
	switch {
	case s == nil:
	case p.ServerKey:
		s.BindNoPerson()
	default:
		s.Bind(p.Account)
	}
	return s
}

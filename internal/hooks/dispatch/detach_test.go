package dispatch

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type detaching struct {
	fake
	deadline *time.Duration
	env      *hookrun.Env
}

func (detaching) ContentConsented(c hookrun.Consent) bool {
	return slices.Contains(c.Agents, "fake")
}

func (d detaching) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		"fake-end": func(context.Context, hookrun.Env) error { panic("ran the handler of an early detach") },
		"fake-drain": func(ctx context.Context, env hookrun.Env) error {
			dl, _ := ctx.Deadline()
			*d.deadline, *d.env = time.Until(dl), env
			return nil
		},
	}
}

func (detaching) EarlyDetach(event string, getenv func(string) string) ([]string, bool) {
	if event != "fake-end" {
		return nil, false
	}
	if getenv("FAKE_SESSION") == "" {
		return nil, true
	}
	return []string{"hook", "--user", "fake-drain"}, true
}

func (detaching) TimeoutFor(event string) time.Duration {
	if event == "fake-drain" {
		return 30 * time.Second
	}
	return 0
}

func TestEarlyDetachRunsBeforeAnythingIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var deadline time.Duration
	var env hookrun.Env
	h.deps.Agents = agents.New(detaching{fake: fake{ran: &h.ran}, deadline: &deadline, env: &env})
	h.deps.Profile = func() Profile { panic("read the profile before detaching") }
	var detached [][]string
	h.deps.Detach = func(dir string, args ...string) { detached = append(detached, append([]string{dir}, args...)) }
	r := request("fake-end")
	r.Cwd = ""
	r.Getenv = func(k string) string { return map[string]string{"FAKE_SESSION": "s1"}[k] }
	if Run(context.Background(), h.deps, r) != 0 {
		t.Fatal("status")
	}
	home, _ := os.UserHomeDir()
	if len(detached) != 1 || !slices.Equal(detached[0], []string{home, "hook", "--user", "fake-drain"}) {
		t.Fatalf("detached %v", detached)
	}
	r.Getenv = func(string) string { return "" }
	Run(context.Background(), h.deps, r)
	if len(detached) != 1 {
		t.Fatalf("detached without a session: %v", detached)
	}
}

func TestAnAgentsTimeoutConsentAndHistoryLookupReachTheHandler(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var deadline time.Duration
	var env hookrun.Env
	h.deps.Agents = agents.New(detaching{fake: fake{ran: &h.ran}, deadline: &deadline, env: &env})
	h.deps.Profile = func() Profile {
		return Profile{ServerKey: true, Agents: []string{"fake"}, Routing: hookrun.NewRouting("work", nil)}
	}
	var asked []string
	h.deps.HistoryDone = func(account, profile, enrollment, source, sessionID string) (map[string]int64, bool) {
		asked = []string{account, profile, enrollment, source, sessionID}
		return map[string]int64{"": 1}, true
	}
	r := request("fake-drain")
	r.Getenv = func(string) string { return "" }
	Run(context.Background(), h.deps, r)
	if deadline < 20*time.Second {
		t.Fatalf("handler deadline %v, want the agent's 30s", deadline)
	}
	if env.Getenv == nil || env.HistoryDone == nil {
		t.Fatal("the handler got no environment or history lookup")
	}
	if env.ConsentForTool == nil || !env.ConsentForTool("fake", env.Consent(nil)) || env.ConsentForTool("unknown", env.Consent(nil)) {
		t.Fatal("the handler could not resolve the configured agent's consent")
	}
	if got, ok := env.HistoryDone("enr", "agentx", "s1"); !ok || got[""] != 1 || !slices.Equal(asked, []string{sendas.NoPersonLane, "work", "enr", "agentx", "s1"}) {
		t.Fatalf("lookup %v %v asked %v", got, ok, asked)
	}
}

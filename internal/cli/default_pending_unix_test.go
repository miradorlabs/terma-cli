//go:build unix

package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func runSessionStartHook(t *testing.T, bin, root, sessionID string) {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"session_id": sessionID, "cwd": root, "hook_event_name": "SessionStart", "source": "startup"})
	cmd := exec.Command(bin, "hook", "--user", "session-start")
	cmd.Dir, cmd.Stdin = root, strings.NewReader(string(payload))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("session-start hook in %s: %v\n%s", root, err, out)
	}
}

func spooledAwaiting(t *testing.T, stateDir, sessionID string) (awaiting, enrolled int) {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(stateDir, spool.Dir, spool.EventsFile))
	for _, line := range strings.Split(string(data), "\n") {
		var e spool.Event
		if json.Unmarshal([]byte(line), &e) != nil || e.SessionID != sessionID {
			continue
		}
		if e.AwaitState != "" {
			awaiting++
		} else if e.Enrollment != "" {
			enrolled++
		}
	}
	return awaiting, enrolled
}

func TestAHookEventWithNoDefaultWaitsInTheSpoolAndReachesTheDefaultAfterTheRepair(t *testing.T) {
	for _, tool := range []string{"git", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	bin := termaBinary(t)
	f := newFakeAuth(t)
	authSandbox(t, f)
	sandboxMachine(t)
	configDir, stateDir := t.TempDir(), t.TempDir()
	useDirs(t, configDir, stateDir)
	ingest := newE2EIngest(t)
	for k, v := range map[string]string{
		"TERMA_CONFIG_DIR": configDir, "TERMA_STATE_DIR": stateDir, "TERMA_OTLP_URL": ingest.URL,
		"TERMA_POLICY_STUB": "", "TERMA_HOOKS": "", "CODEX_HOME": t.TempDir(),
		"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": filepath.Join(t.TempDir(), "gitconfig"),
	} {
		t.Setenv(k, v)
	}
	f.policyBodies = map[string]string{acmeAPI: policyBody("github.com/acme/api")}
	const aliceID = "11111111-aaaa-4aaa-8aaa-111111111111"
	f.grant("code-alice", aliceID)
	stdin := identityLine(aliceID, orgA().ID) + `{"code":"code-alice"}` + "\n"
	if stdout, stderr, err := (termaRun{within: 30 * time.Second, stdin: strings.NewReader(stdin)}).exec(t,
		"setup", "-y", "--desktop-grant", "--insecure-storage", "--relay-service", "off",
		"--project", acmeAPI, "--harness", "claude"); err != nil {
		t.Fatalf("setup: %v\n%s\n%s", err, stdout, stderr)
	}

	relayDir, err := daemon.Dir(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	daemon.Stop(relayDir)
	unlock, err := flock.TryLock(filepath.Join(relayDir, daemon.LockFile))
	if err != nil {
		t.Fatalf("hold the relay lock so no relay repairs the state behind this test: %v", err)
	}
	t.Cleanup(unlock)

	withDefault := f.projects
	f.projects = map[string][]project{orgA().ID: projectsIn(orgA().ID)[:2]}
	st, _, err := routing.Load(stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := routing.Replace(stateDir, config.DefaultProfile, nil, st.Account, func(s *routing.State) error {
		_, err := s.Select(st.Teams[0])
		return err
	})
	if err != nil || len(legacy.Teams) != 1 || legacy.Teams[0].Personal {
		t.Fatalf("an earlier release's state with no default: %+v, %v", legacy, err)
	}

	scratch := e2eGitCheckout(t, "me/scratch")
	runSessionStartHook(t, bin, scratch, "e2e-awaiting-default")
	if awaiting, _ := spooledAwaiting(t, stateDir, "e2e-awaiting-default"); awaiting == 0 {
		t.Fatal("the hook spooled no event awaiting the default project")
	}
	_, _ = runTerma(t, "spool", "flush")
	if got := ingest.matches("e2e-awaiting-default"); len(got) != 0 {
		t.Fatalf("delivered %+v before the default existed", got)
	}
	if awaiting, _ := spooledAwaiting(t, stateDir, "e2e-awaiting-default"); awaiting == 0 {
		t.Fatal("a flush before the repair dropped the events awaiting the default project")
	}

	f.projects = withDefault
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if before, _, err := routing.Load(stateDir, config.DefaultProfile); err != nil || before.Account != cfg.Account {
		t.Fatalf("before the repair: state %+v, %v; profile account %q", before, err, cfg.Account)
	} else if _, ok := routing.DefaultTeam(before); ok {
		t.Fatalf("something added the default before this test's repair: %v", teamIDs(before))
	}
	id, err := testApp.relayDeps().RepairDefault(t.Context(), cfg)
	if err != nil || id == "" {
		t.Fatalf("repair = %q, %v", id, err)
	}
	if out, err := runTerma(t, "spool", "flush"); err != nil {
		t.Fatalf("flush after the repair: %v\n%s", err, out)
	}
	if running, ok := daemon.RunningRelay(relayDir); ok {
		t.Fatalf("a relay (%+v) ran during a hook-only test", running)
	}
	got := ingest.matches("e2e-awaiting-default")
	if len(got) == 0 {
		t.Fatal("events awaiting the default project were not delivered after the repair")
	}
	for _, d := range got {
		if d.project != teamsPersonalTeam {
			t.Fatalf("delivered to %q, want the default project", d.project)
		}
	}
}

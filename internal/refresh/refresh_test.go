package refresh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

func TestTheMachineRefreshCarriesOnPastAFailure(t *testing.T) {
	t.Parallel()
	r := Refresher{Version: "v1.2.3", Agents: agents.New(
		agentstest.Refreshing{Agent: agentstest.Agent{ID: "broken"}, Err: errors.New("permission denied")},
		agentstest.Refreshing{Agent: agentstest.Agent{ID: "fine"}, Path: "/home/dev/.fine/settings.json"},
		agentstest.Refreshing{Agent: agentstest.Agent{ID: "current"}},
	)}
	changed, _, err := r.Machine()
	if len(changed) != 1 || changed[0] != "/home/dev/.fine/settings.json" {
		t.Fatalf("changed = %v", changed)
	}
	if err == nil || err.Error() != "broken: permission denied" {
		t.Fatalf("err = %v", err)
	}
}

func TestAnUpgradeRefreshesOnceAndRetriesAFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	failing := Refresher{StateDir: dir, Version: "v3.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Err: errors.New("busy")})}
	if up, err := failing.AfterUpgrade(t.Context()); !up.Due || err == nil {
		t.Fatalf("AfterUpgrade = %+v, %v", up, err)
	}
	fine := Refresher{StateDir: dir, Version: "v3.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"})}
	if up, err := fine.AfterUpgrade(t.Context()); !up.Due || err != nil || len(up.Changed) != 1 {
		t.Fatalf("the retry = %+v, %v", up, err)
	}
	if up, _ := fine.AfterUpgrade(t.Context()); up.Due {
		t.Fatal("a refreshed release refreshed again")
	}
}

func TestARefreshRecordsTheBuildOnlyWhenNothingFailed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	failing := Refresher{StateDir: dir, Version: "v4.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Err: errors.New("busy")})}
	if _, err := failing.Run(t.Context()); err == nil {
		t.Fatal("Run did not report the failure")
	}
	if !selfupdate.NeedsRefresh(dir, "v4.0.0") {
		t.Fatal("a failed refresh was recorded")
	}
	fine := Refresher{StateDir: dir, Version: "v4.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"})}
	if res, err := fine.Run(t.Context()); err != nil || len(res.Changed) != 1 {
		t.Fatalf("Run = %v, %v", res, err)
	}
	if selfupdate.NeedsRefresh(dir, "v4.0.0") {
		t.Fatal("a clean refresh was not recorded")
	}
}

func TestARefreshRewritesAStaleRelayService(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	calls := 0
	stale := Refresher{StateDir: dir, Version: "v5.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"}),
		RelayService: func(context.Context) (string, bool, error) { calls++; return "/svc.plist", true, nil }}
	res, err := stale.Run(t.Context())
	changed := res.Changed
	if err != nil || calls != 1 || !slices.Equal(changed, []string{"/x", "/svc.plist"}) {
		t.Fatalf("Run = %v, %v after %d service refreshes", changed, err, calls)
	}
	current := Refresher{StateDir: dir, Version: "v5.0.0", Agents: agents.New(agentstest.Agent{ID: "a"}),
		RelayService: func(context.Context) (string, bool, error) { return "/svc.plist", false, nil }}
	if res, err := current.Run(t.Context()); err != nil || len(res.Changed) != 0 {
		t.Fatalf("a current service was reported refreshed: %v, %v", res, err)
	}
}

func TestAFailedRelayServiceRefreshIsRetried(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broken := Refresher{StateDir: dir, Version: "v6.0.0", Agents: agents.New(agentstest.Refreshing{Agent: agentstest.Agent{ID: "a"}, Path: "/x"}),
		RelayService: func(context.Context) (string, bool, error) {
			return "", false, errors.New("launchctl bootstrap: denied")
		}}
	up, err := broken.AfterUpgrade(t.Context())
	if !up.Due || err == nil || !strings.Contains(err.Error(), "relay service: launchctl bootstrap: denied") || !slices.Equal(up.Changed, []string{"/x"}) {
		t.Fatalf("AfterUpgrade = %+v, %v", up, err)
	}
	if !selfupdate.NeedsRefresh(dir, "v6.0.0") {
		t.Fatal("a failed service refresh was recorded as done")
	}
	fixed := broken
	fixed.RelayService = func(context.Context) (string, bool, error) { return "/svc.plist", true, nil }
	if up, err := fixed.AfterUpgrade(t.Context()); err != nil || !slices.Contains(up.Changed, "/svc.plist") {
		t.Fatalf("the retry = %+v, %v", up, err)
	}
}

func TestMachineRefreshUpdatesInstalledUserHooks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	installedPath := filepath.Join(dir, "installed", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(installedPath), 0o700); err != nil {
		t.Fatal(err)
	}
	stale := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"[ -x '/usr/local/bin/terma' ] && '/usr/local/bin/terma' hook --user old-event || true"}]}]}}`
	if err := os.WriteFile(installedPath, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	absentPath := filepath.Join(dir, "absent", "hooks.json")
	installed := agentstest.UserHooked{Agent: agentstest.Agent{ID: "installed"}, Path: installedPath}
	absent := agentstest.UserHooked{Agent: agentstest.Agent{ID: "absent"}, Path: absentPath}
	r := Refresher{
		Version: "v7.0.0",
		Agents:  agents.New(installed, absent).Support(installed, absent),
	}
	changed, _, err := r.Machine()
	if err != nil {
		t.Fatalf("Machine: %v", err)
	}
	if !slices.Equal(changed, []string{installedPath}) {
		t.Fatalf("changed = %v, want [%s]", changed, installedPath)
	}
	got, err := os.ReadFile(installedPath)
	if err != nil || !strings.Contains(string(got), "hook --user installed-stop") {
		t.Fatalf("refreshed hooks file = %q, %v", got, err)
	}
	if _, err := os.Stat(absentPath); !os.IsNotExist(err) {
		t.Fatalf("absent hooks file should not have been created: err=%v", err)
	}
}

type probingAgent struct {
	agentstest.UserHooked
}

func (a probingAgent) PlanUserHooksStatic(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	return a.UserHooked.PlanUserHooks(dir, command, install)
}

func (a probingAgent) PlanUserHooks(string, func(string) string, bool) (hookmgr.Plan, error) {
	return hookmgr.Plan{}, errors.New("version probe")
}

type probingMachine struct{ agentstest.Agent }

func (probingMachine) RefreshMachine() (string, bool, error) {
	return "", false, errors.New("version probe")
}

func (probingMachine) RefreshMachineStatic() (string, bool, error) {
	return "machine", true, nil
}

func TestBackgroundRefreshUsesStaticPlansForInstalledHooksAndMachineRefreshers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	stale := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"[ -x '/usr/local/bin/terma' ] && '/usr/local/bin/terma' hook --user old-event || true"}]}]}}`
	if err := os.WriteFile(path, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	a := probingAgent{agentstest.UserHooked{Agent: agentstest.Agent{ID: "installed"}, Path: path}}
	b := probingMachine{agentstest.Agent{ID: "machine"}}
	r := Refresher{Agents: agents.New(a, b).Support(a, b), Background: true}
	changed, _, err := r.Machine()
	if err != nil || !slices.Equal(changed, []string{"machine", path}) {
		t.Fatalf("background refresh = %v, %v", changed, err)
	}
	r.Background = false
	if _, _, err := r.Machine(); err == nil || strings.Count(err.Error(), "version probe") != 2 {
		t.Fatalf("interactive refresh did not check both versions: %v", err)
	}
}

type trustingUserHooked struct {
	agentstest.UserHooked
	syncCalls int
	syncFn    func(hooksFile string, command func(event string) string) (agents.TrustSync, error)
	modes     []agents.HookTrustMode
}

func (a *trustingUserHooked) SyncHookTrust(hooksFile string, command func(event string) string, mode agents.HookTrustMode) (agents.TrustSync, error) {
	a.syncCalls++
	a.modes = append(a.modes, mode)
	return a.syncFn(hooksFile, command)
}

func TestMachineRefreshPropagatesHookTrustFailureAndRetriesWhenPlanEmpty(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stateDir := t.TempDir()
	hooksPath := filepath.Join(dir, "hooks.json")
	stale := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"[ -x '/usr/local/bin/terma' ] && '/usr/local/bin/terma' hook --user old-event || true"}]}]}}`
	if err := os.WriteFile(hooksPath, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	failTrust := true
	ag := &trustingUserHooked{
		UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "trusting"}, Path: hooksPath},
		syncFn: func(string, func(string) string) (agents.TrustSync, error) {
			if failTrust {
				return agents.TrustSync{}, errors.New("config.toml locked")
			}
			return agents.TrustSync{Approved: 1}, nil
		},
	}
	r := Refresher{
		StateDir: stateDir,
		Version:  "v8.0.0",
		Agents:   agents.New(ag).Support(ag),
	}
	if _, err := r.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "config.toml locked") {
		t.Fatalf("first Run = %v, want trust failure", err)
	}
	if !selfupdate.NeedsRefresh(stateDir, "v8.0.0") {
		t.Fatal("failed SyncHookTrust was recorded as refreshed")
	}
	failTrust = false
	res, err := r.Run(t.Context())
	changed := res.Changed
	if err != nil {
		t.Fatalf("retry Run: %v", err)
	}
	if ag.syncCalls != 2 || !slices.Equal(ag.modes, []agents.HookTrustMode{agents.TrustRefresh, agents.TrustRefresh}) {
		t.Fatalf("syncCalls = %d in modes %v, want 2 refreshes", ag.syncCalls, ag.modes)
	}
	if !slices.Equal(changed, []string{hooksPath}) {
		t.Fatalf("retry changed = %v, want [%s]", changed, hooksPath)
	}
	if selfupdate.NeedsRefresh(stateDir, "v8.0.0") {
		t.Fatal("successful retry was not recorded as refreshed")
	}
}

func TestARefreshMigratesAfterTheRelayStepAndRetriesAFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var order []string
	service := func(err error) func(context.Context) (string, bool, error) {
		return func(context.Context) (string, bool, error) { order = append(order, "relay"); return "", false, err }
	}
	migrate := func(err error) func(context.Context) ([]string, error) {
		return func(context.Context) ([]string, error) {
			order = append(order, "migrate")
			return []string{"/state/routing/default.json"}, err
		}
	}
	r := Refresher{StateDir: dir, Version: "v3.1.0", Agents: agents.New(), RelayService: service(nil), Migrate: migrate(nil)}
	res, err := r.Run(t.Context())
	changed := res.Changed
	if err != nil || !slices.Equal(changed, []string{"/state/routing/default.json"}) || !slices.Equal(order, []string{"relay", "migrate"}) {
		t.Fatalf("Run = %v, %v in order %v; want the migrated file, after the relay step", changed, err, order)
	}
	if selfupdate.NeedsRefresh(dir, "v3.1.0") {
		t.Fatal("a refresh that migrated is still due")
	}

	failed := Refresher{StateDir: t.TempDir(), Version: "v3.1.0", Agents: agents.New(), RelayService: service(nil), Migrate: migrate(errors.New("keychain locked"))}
	if _, err := failed.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "keychain locked") {
		t.Fatalf("Run with a failed migration = %v", err)
	}
	if !selfupdate.NeedsRefresh(failed.StateDir, "v3.1.0") {
		t.Fatal("a refresh whose migration failed is not retried")
	}

	order = nil
	blocked := Refresher{StateDir: t.TempDir(), Version: "v3.1.0", Agents: agents.New(), RelayService: service(errors.New("a pre-routing relay is still running")), Migrate: migrate(nil)}
	if res, err := blocked.Run(t.Context()); err == nil || len(res.Changed) != 0 || !slices.Equal(order, []string{"relay"}) {
		t.Fatalf("Run with a failed relay step = %v, %v in order %v; want nothing migrated", res, err, order)
	}
}

func TestAReadOnlyRefreshIsRecordedAndReported(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ro := &config.ReadOnlyError{Path: "/nix/store/x/settings.json", Err: os.ErrPermission}
	r := Refresher{StateDir: dir, Version: "v9.0.0", Agents: agents.New(
		agentstest.Refreshing{Agent: agentstest.Agent{ID: "frozen"}, Path: "/home/dev/.frozen/hooks.json", Changed: true, Err: ro},
		agentstest.Refreshing{Agent: agentstest.Agent{ID: "fine"}, Path: "/home/dev/.fine/settings.json"},
	)}
	res, err := r.Run(t.Context())
	if err != nil || !slices.Equal(res.Changed, []string{"/home/dev/.frozen/hooks.json", "/home/dev/.fine/settings.json"}) || len(res.ReadOnly) != 1 {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if selfupdate.NeedsRefresh(dir, "v9.0.0") {
		t.Fatal("a refresh that met only read-only files was not recorded")
	}
	up, err := r.AfterUpgrade(t.Context())
	if err != nil || up.Due {
		t.Fatalf("the read-only refresh ran again after it was recorded: %+v, %v", up, err)
	}
}

func TestAMixedRefreshFailureIsNotRecorded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ro := &config.ReadOnlyError{Path: "/nix/store/x/settings.json", Err: os.ErrPermission}
	r := Refresher{StateDir: dir, Version: "v9.1.0", Agents: agents.New(
		agentstest.Refreshing{Agent: agentstest.Agent{ID: "mixed"}, Err: errors.Join(ro, errors.New("corrupt"))},
	)}
	if up, err := r.AfterUpgrade(t.Context()); err == nil || !strings.Contains(err.Error(), "corrupt") || len(up.ReadOnly) != 0 {
		t.Fatalf("AfterUpgrade = %+v, %v", up, err)
	}
	if !selfupdate.NeedsRefresh(dir, "v9.1.0") {
		t.Fatal("a refresh with a hard failure was recorded")
	}
}

func TestARefreshKeepsTheDataDirectoryAHookWasGiven(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	hooks := filepath.Join(t.TempDir(), "settings.json")
	clean := agentstest.CleanHooked{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "clean"}, Path: hooks}}
	installed := map[string]string{"XDG_DATA_HOME": "/data", "TERMA_CONFIG_DIR": "/c"}
	plan, err := clean.PlanUserHooks(filepath.Dir(hooks), hookmgr.UserHookCommandIn("/opt/terma", installed), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := hookmgr.Apply(filepath.Dir(hooks), plan); err != nil {
		t.Fatal(err)
	}
	r := Refresher{ConfigDir: "/c", StateDir: filepath.Join(home, ".local", "state", "terma"), Getenv: func(string) string { return "" }, Agents: agents.New(clean).Support(clean)}
	changed, _, err := r.Machine()
	data, _ := os.ReadFile(hooks)
	if err != nil || !strings.Contains(string(data), "XDG_DATA_HOME='/data'") || !strings.Contains(string(data), "TERMA_STATE_DIR=") {
		t.Fatalf("refresh changed %v, %v:\n%s", changed, err, data)
	}
}

func TestOnlyTheFullRefreshSyncsTheCoachGuide(t *testing.T) {
	state := t.TempDir()
	calls := 0
	r := Refresher{StateDir: state, Agents: agents.New(), CoachGuide: func(ctx context.Context) {
		if ctx != t.Context() {
			t.Error("lost refresh context")
		}
		calls++
	}}
	if changed, _, err := r.Machine(); err != nil || len(changed) != 0 || calls != 0 {
		t.Fatalf("Machine = %v, %v, coach calls = %d", changed, err, calls)
	}
	if _, err := os.Stat(filepath.Join(state, coach.DirName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected coach directory: %v", err)
	}
	if changed, _, err := r.machine(t.Context()); err != nil || len(changed) != 0 || calls != 1 {
		t.Fatalf("machine = %v, %v, coach calls = %d", changed, err, calls)
	}
}

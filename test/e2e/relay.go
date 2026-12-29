package e2e

import (
	"encoding/json"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type RelayOptions struct {
	Start     bool
	Service   ServiceManager
	Hold      time.Duration
	ServerKey bool
	NoKey     bool
	Content   bool
	Withhold  string
}

var relayAddrs sync.Map

func reserveRelayAddr(t *testing.T) string {
	t.Helper()
	const firstPort, ephemeralStart = 20000, 32768
	for range 100 {
		addr := "127.0.0.1:" + strconv.Itoa(firstPort+rand.IntN(ephemeralStart-firstPort))
		if _, taken := relayAddrs.LoadOrStore(addr, true); taken {
			continue
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			relayAddrs.Delete(addr)
			continue
		}
		_ = ln.Close()
		t.Cleanup(func() { relayAddrs.Delete(addr) })
		return addr
	}
	t.Fatal("could not reserve a loopback relay port below the ephemeral range")
	return ""
}

func (sb *Sandbox) UseRelay(o RelayOptions) {
	t := sb.T
	t.Helper()
	acct := sb.StartAccount()
	prompts, tools := !o.Content, !o.Content
	switch o.Withhold {
	case "prompts":
		prompts, tools = true, false
	case "tool content":
		prompts, tools = false, true
	}
	promptsWas, toolsWas := acct.withholdPrompts.Swap(prompts), acct.withholdTools.Swap(tools)
	if promptsWas != prompts || toolsWas != tools {
		sb.Setup(nil, "--project", sb.ProjectID, "--harness", sb.setupList())
		sb.Receiver.Reset()
	}
	sb.relayed = true
	sb.relayAddr = reserveRelayAddr(t)
	if o.Hold > 0 {
		sb.ExtraEnv = append(sb.ExtraEnv, "TERMA_RELAY_HOLD="+o.Hold.String())
	}
	if o.ServerKey || o.NoKey {
		projectKeys := map[string]string{}
		if !o.NoKey {
			projectKeys[sb.ProjectID] = liveKey
		}
		keys, _ := json.Marshal(map[string]any{"keys": projectKeys})
		if err := os.WriteFile(filepath.Join(sb.TermaConfig, "keys.json"), keys, 0o600); err != nil {
			t.Fatal(err)
		}
		sb.editProfile("default", func(p map[string]any) {
			p["server_key_sign_in"] = true
			p["server_key_auth_url"] = acct.srv.URL
			delete(p, "account")
		})
		statePath := filepath.Join(sb.TermaConfig, "routing", "default.json")
		if raw, err := os.ReadFile(statePath); err == nil {
			var st map[string]any
			if err := json.Unmarshal(raw, &st); err != nil {
				t.Fatal(err)
			}
			st["account"] = "no_person"
			if out, err := json.Marshal(st); err != nil {
				t.Fatal(err)
			} else {
				sb.writeAbs(statePath, string(out))
			}
		}
	}
	agents := append([]string{"claude", "codex"}, sb.RelayAgents...)
	recorded := sb.recordedHarnesses()
	for _, a := range agents {
		if !slices.Contains(recorded, a) && !slices.Contains(sb.SetupAgents, a) {
			recorded = append(recorded, a)
		}
	}
	sb.recordHarnesses(recorded)
	sb.terma(sb.Repo, "relay", "setup", "--no-start", "--addr", sb.relayAddr, "--harness", strings.Join(agents, ","))
	t.Cleanup(sb.StopRelay)
	if o.Start {
		sb.StartRelay()
	}
	if o.Service != nil {
		sb.StartServiceRelay(o.Service)
	}
}

type ServiceManager func(ran time.Duration) time.Duration

func Systemd(time.Duration) time.Duration { return 5 * time.Second }

func Launchd(ran time.Duration) time.Duration { return max(0, 5*time.Second-ran) }

func (sb *Sandbox) StartServiceRelay(manager ServiceManager) {
	t := sb.T
	t.Helper()
	sb.serviceRelay = true
	logPath := filepath.Join(sb.Dir, "relay.log")
	stop := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	sb.stopService = func() { once.Do(func() { close(stop) }) }
	go func() {
		defer close(done)
		for {
			began := time.Now()
			cmd := exec.Command(sb.Terma, "relay", "run", "--service", "--idle", "0", "--quiet")
			cmd.Env, cmd.Dir = sb.termaEnv(), sb.Repo
			f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err == nil {
				cmd.Stdout, cmd.Stderr = f, f
			}
			err = cmd.Run()
			if f != nil {
				_ = f.Close()
			}
			if err == nil {
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(manager(time.Since(began))):
			}
		}
	}()
	t.Cleanup(func() { sb.StopRelay(); <-done })
	sb.logRelayOnFailure(logPath)
	if !sb.waitRelay(10 * time.Second) {
		data, _ := os.ReadFile(logPath)
		t.Fatalf("the service's relay never came up on %s:\n%s", sb.relayAddr, data)
	}
}

func (sb *Sandbox) recordedHarnesses() []string {
	data, err := os.ReadFile(filepath.Join(sb.TermaConfig, "config.json"))
	if err != nil {
		sb.T.Fatal(err)
	}
	var file struct {
		Profiles map[string]struct {
			Harnesses []string `json:"harnesses"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		sb.T.Fatal(err)
	}
	return file.Profiles["default"].Harnesses
}

func (sb *Sandbox) recordHarnesses(agents []string) {
	path := filepath.Join(sb.TermaConfig, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		sb.T.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(data, &file); err != nil {
		sb.T.Fatal(err)
	}
	file["profiles"].(map[string]any)["default"].(map[string]any)["harnesses"] = agents
	data, _ = json.Marshal(file)
	sb.writeAbs(path, string(data))
}

func (sb *Sandbox) StartRelay() {
	t := sb.T
	t.Helper()
	cmd := exec.Command(sb.Terma, "relay", "run", "--idle", "0", "--quiet")
	cmd.Env = append(sb.termaEnv(), "TERMA_RELAY_DEBUG=1")
	cmd.Dir = sb.Repo
	logPath := filepath.Join(sb.Dir, "relay.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start relay: %v", err)
	}
	go func() { _ = cmd.Wait(); _ = logFile.Close() }()
	sb.logRelayOnFailure(logPath)
	if !sb.waitRelay(10 * time.Second) {
		data, _ := os.ReadFile(logPath)
		t.Fatalf("relay never came up on %s:\n%s", sb.relayAddr, data)
	}
}

func (sb *Sandbox) logHookRelayOnFailure() {
	dir := filepath.Join(sb.TermaConfig, "relay")
	sb.logRelayOnFailure(filepath.Join(dir, "activity.log"))
	sb.logRelayOnFailure(filepath.Join(dir, "daemon.log"))
}

func (sb *Sandbox) logRelayOnFailure(logPath string) {
	t := sb.T
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		data, _ := os.ReadFile(logPath)
		t.Logf("relay log:\n%s", tail(string(data), 4000))
		for _, name := range []string{"stats-prev.json", "stats.json"} {
			data, _ := os.ReadFile(filepath.Join(sb.TermaConfig, "relay", name))
			t.Logf("%s: %s", name, strings.Join(strings.Fields(string(data)), " "))
		}
		claims, _ := filepath.Glob(filepath.Join(sb.TermaConfig, "relay", "claims", "*.json"))
		for _, c := range claims {
			data, _ := os.ReadFile(c)
			t.Logf("claim %s: %s", filepath.Base(c), data)
		}
		hooks, _ := os.ReadDir(sb.payloadDir())
		for _, h := range hooks {
			name := h.Name()
			if ns, event, ok := strings.Cut(strings.TrimSuffix(name, ".json"), "-"); ok {
				if n, err := strconv.ParseInt(ns, 10, 64); err == nil {
					t.Logf("hook %s at %s", event, time.Unix(0, n).Format("15:04:05.000"))
				}
			}
		}
	})
}

func (sb *Sandbox) WaitRelayCount(prefix string, n int, timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if c, ok := sb.relayStatsLive(); ok && sum(c, prefix) >= n {
			return true
		}
	}
	return false
}

func (sb *Sandbox) WaitRelaySettled(timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if c, ok := sb.relayStatsLive(); ok && sum(c, "received.") > 0 && sum(c, "received.") <= sum(c, "forwarded.")+sum(c, "dropped.") {
			return true
		}
	}
	return false
}

func (sb *Sandbox) waitRelay(timeout time.Duration) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, ok := sb.relayStatsLive(); ok {
			return true
		}
	}
	return false
}

func (sb *Sandbox) StopRelay() {
	if sb.stopService != nil {
		sb.stopService()
	}
	dir := filepath.Join(sb.TermaConfig, "relay")
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		pid := recordedPID(dir)
		if pid <= 0 {
			if !relayLocked(dir) {
				return
			}
			continue
		}
		if stopRelay(dir, pid) != nil {
			return
		}
		for until := time.Now().Add(10 * time.Second); recordedPID(dir) == pid && time.Now().Before(until); {
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func relayLocked(dir string) bool {
	f, err := os.Open(filepath.Join(dir, "daemon.lock"))
	if err != nil {
		return false
	}
	defer f.Close()
	return lockHeld(f)
}

func recordedPID(dir string) int {
	data, err := os.ReadFile(filepath.Join(dir, "daemon.json"))
	if err != nil {
		return 0
	}
	var rec struct {
		PID int `json:"pid"`
	}
	_ = json.Unmarshal(data, &rec)
	return rec.PID
}

func (sb *Sandbox) relayToken() string {
	data, _ := os.ReadFile(filepath.Join(sb.TermaConfig, "relay", "token"))
	return strings.TrimSpace(string(data))
}

func (sb *Sandbox) relayStatsLive() (map[string]int, bool) {
	req, _ := http.NewRequest(http.MethodGet, "http://"+sb.relayAddr+"/stats", nil)
	req.Header.Set("Authorization", "Bearer "+sb.relayToken())
	resp, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	var snap struct {
		Counters map[string]int `json:"counters"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&snap) != nil {
		return nil, false
	}
	return snap.Counters, true
}

func (sb *Sandbox) RelayStats() map[string]int {
	if c, ok := sb.relayStatsLive(); ok {
		return c
	}
	data, err := os.ReadFile(filepath.Join(sb.TermaConfig, "relay", "stats.json"))
	if err != nil {
		return nil
	}
	var snap struct {
		Counters map[string]int `json:"counters"`
	}
	_ = json.Unmarshal(data, &snap)
	return snap.Counters
}

func sum(c map[string]int, prefix string) int {
	n := 0
	for k, v := range c {
		if strings.HasPrefix(k, prefix) {
			n += v
		}
	}
	return n
}

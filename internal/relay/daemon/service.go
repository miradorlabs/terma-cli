package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay/service"
)

func serviceName(stateDir string) string {
	def, _ := config.DefaultStateDir()
	return service.Label(stateDir, def)
}

var relayEnvKeys = []string{"TERMA_CONFIG_DIR", "TERMA_STATE_DIR", "TERMA_ENV", "XDG_CONFIG_HOME", "XDG_STATE_HOME",
	"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "TERMA_RELAY_HOLD"}

func callerEnv() map[string]string {
	env := map[string]string{}
	for _, k := range relayEnvKeys {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	return env
}

func RecordEnv(dir string) error {
	data, err := json.MarshalIndent(callerEnv(), "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(filepath.Join(dir, EnvFile), append(data, '\n'), 0o600)
}

func RecordedEnv(dir string) (map[string]string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, EnvFile))
	if err != nil {
		return nil, false
	}
	env := map[string]string{}
	if json.Unmarshal(data, &env) != nil {
		return nil, false
	}
	return env, true
}

func relayEnv(dir string) map[string]string {
	if env, ok := RecordedEnv(dir); ok {
		return env
	}
	return callerEnv()
}

func withRelayEnv(base []string, env map[string]string) []string {
	out := make([]string, 0, len(base)+len(env))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(relayEnvKeys, k) {
			out = append(out, kv)
		}
	}
	for _, k := range relayEnvKeys {
		if v, ok := env[k]; ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func Service(stateDir string) (service.Manager, error) {
	return serviceWith(stateDir, callerEnv())
}

func serviceWith(stateDir string, env map[string]string) (service.Manager, error) {
	dir, err := Dir(stateDir)
	if err != nil {
		return service.Manager{}, err
	}
	return service.Manager{Name: serviceName(stateDir), RelayDir: dir, Env: env, StopRelay: func() { Stop(dir) }}, nil
}

func InstallService(ctx context.Context, stateDir string) (string, error) {
	m, err := Service(stateDir)
	if err != nil {
		return "", err
	}
	path, err := install(ctx, stateDir, m)
	if err != nil {
		return "", err
	}
	return path, RecordEnv(m.RelayDir)
}

func install(ctx context.Context, stateDir string, m service.Manager) (string, error) {
	if !service.Supported() {
		return "", fmt.Errorf("a relay service is not supported on %s; hooks start the relay on demand", runtime.GOOS)
	}
	m, err := asThisTerma(m)
	if err != nil {
		return "", err
	}
	if _, err := Token(stateDir); err != nil {
		return "", err
	}
	return m.Install(ctx)
}

func asThisTerma(m service.Manager) (service.Manager, error) {
	var err error
	if m.Exe, err = procinfo.AbsExecutable(); err != nil {
		return m, err
	}
	m.StartSupervisor = func() error {
		sup := exec.Command(m.Exe, "relay", "supervise")
		procinfo.Detach(sup)
		if err := sup.Start(); err != nil {
			return err
		}
		return sup.Process.Release()
	}
	return m, nil
}

func StartService(ctx context.Context, stateDir string) error {
	m, err := thisService(stateDir)
	if err != nil {
		return err
	}
	return m.Start(ctx)
}

func RestartService(ctx context.Context, stateDir string) error {
	m, err := thisService(stateDir)
	if err != nil {
		return err
	}
	return m.Restart(ctx)
}

func thisService(stateDir string) (service.Manager, error) {
	m, err := Service(stateDir)
	if err != nil {
		return m, err
	}
	return asThisTerma(m)
}

type ServiceState struct {
	Path               string
	Installed, Current bool
}

func CheckService(stateDir string) ServiceState { return checkServiceOf(stateDir, "") }

func checkServiceOf(stateDir, exe string) ServiceState {
	dir, err := Dir(stateDir)
	if err != nil {
		return ServiceState{}
	}
	return checkService(stateDir, relayEnv(dir), exe)
}

func CheckServiceHere(stateDir string) ServiceState {
	return checkService(stateDir, callerEnv(), "")
}

func checkService(stateDir string, env map[string]string, exe string) ServiceState {
	m, err := serviceWith(stateDir, env)
	if err != nil {
		return ServiceState{}
	}
	if m.Exe = exe; exe == "" {
		if m.Exe, err = procinfo.AbsExecutable(); err != nil {
			return ServiceState{}
		}
	}
	path, installed := m.Installed()
	return ServiceState{Path: path, Installed: installed, Current: installed && m.Current()}
}

func RefreshService(ctx context.Context, stateDir string) (string, bool, error) {
	dir, err := Dir(stateDir)
	if err != nil {
		return "", false, err
	}
	env := relayEnv(dir)
	state := checkService(stateDir, env, "")
	if !state.Installed || state.Current {
		return state.Path, false, nil
	}
	m, err := serviceWith(stateDir, env)
	if err != nil {
		return "", false, err
	}
	path, err := install(ctx, stateDir, m)
	if err != nil {
		return state.Path, false, err
	}
	return path, true, nil
}

func RemoveService(ctx context.Context, stateDir string) (bool, error) {
	m, err := Service(stateDir)
	if err != nil {
		return false, err
	}
	removed, err := m.Remove(ctx)
	if running, ok := RunningRelay(m.RelayDir); ok && running.Launch == LaunchService {
		Stop(m.RelayDir)
	}
	return removed, err
}

func ServiceInstalled(stateDir string) (string, bool) {
	m, err := Service(stateDir)
	if err != nil {
		return "", false
	}
	return m.Installed()
}

package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

var openCodePluginDepsMu sync.Mutex

func ensureOpenCodePluginDeps(version string) (string, error) {
	if err := CheckPathName("opencode version", version); err != nil {
		return "", err
	}
	openCodePluginDepsMu.Lock()
	defer openCodePluginDepsMu.Unlock()
	dir := filepath.Join(versionsDir(), "opencode", version, "plugin-deps")
	if _, err := os.Stat(filepath.Join(dir, "node_modules", "@opencode-ai", "plugin", "package.json")); err == nil {
		return abs(dir), nil
	}
	tmp := dir + ".partial"
	if err := os.RemoveAll(tmp); err != nil {
		return "", err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", err
	}
	manifest := fmt.Sprintf("{\"dependencies\":{\"@opencode-ai/plugin\":%q}}\n", version)
	if err := os.WriteFile(filepath.Join(tmp, "package.json"), []byte(manifest), 0o644); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "npm", "install", "--silent", "--no-audit", "--no-fund", "--ignore-scripts", "--no-bin-links")
	cmd.Dir = tmp
	cmd.Env = installEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("npm install @opencode-ai/plugin@%s: %v\n%s", version, err, out)
	}
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		return "", err
	}
	return abs(dir), nil
}

func (sb *Sandbox) seedOpenCodePluginDeps(b Binary) {
	t := sb.T
	t.Helper()
	dst := filepath.Join(sb.Home, ".config", "opencode")
	if plugins, _ := os.ReadDir(filepath.Join(dst, "plugins")); len(plugins) == 0 {
		return
	}
	for _, name := range []string{"package.json", "node_modules"} {
		if _, err := os.Lstat(filepath.Join(dst, name)); err == nil {
			return
		}
	}
	src, err := ensureOpenCodePluginDeps(b.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatalf("seed OpenCode %s plugin dependencies: %v", b.Version, err)
	}
}

func installEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		name = strings.ToUpper(name)
		return strings.Contains(name, "PASSWORD") || slices.ContainsFunc([]string{"_KEY", "_TOKEN", "_SECRET", "_AUTH"},
			func(suffix string) bool { return strings.HasSuffix(name, suffix) })
	})
}

package e2e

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
)

func ensureNpmBuild(harness, pkg, bin string, env ...string) func(version string) (string, error) {
	return func(version string) (string, error) {
		if err := CheckPathName(harness+" version", version); err != nil {
			return "", err
		}
		dir := filepath.Join(versionsDir(), harness, version)
		modules := filepath.Join(dir, "node_modules")
		path := filepath.Join(modules, ".bin", npmShim(bin))
		if _, err := os.Stat(path); err == nil {
			if npmPlatformInstalled(dir, pkg, runtime.GOOS, runtime.GOARCH) == nil {
				return abs(path), nil
			}
			if err := os.RemoveAll(modules); err != nil {
				return "", err
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "npm", "install", "--silent", "--no-audit", "--no-fund", "--prefix", dir, pkg+"@"+version)
		cmd.Env = append(installEnv(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.RemoveAll(modules)
			return "", fmt.Errorf("npm install %s@%s: %w\n%s", pkg, version, err, out)
		}
		if err := npmPlatformInstalled(dir, pkg, runtime.GOOS, runtime.GOARCH); err != nil {
			_ = os.RemoveAll(modules)
			return "", fmt.Errorf("npm install %s@%s: %w", pkg, version, err)
		}
		if _, err := os.Stat(path); err != nil {
			_ = os.RemoveAll(modules)
			return "", fmt.Errorf("npm install %s@%s: no %s executable: %w", pkg, version, bin, err)
		}
		return abs(path), nil
	}
}

func npmPlatformInstalled(dir, pkg, goos, goarch string) error {
	manifest := filepath.Join(dir, "node_modules", pkg, "package.json")
	data, err := os.ReadFile(manifest)
	if err != nil {
		return fmt.Errorf("%s is not installed: %w", pkg, err)
	}
	var doc struct {
		Optional map[string]string `json:"optionalDependencies"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("%s: %w", manifest, err)
	}
	want := npmPlatformPackages(pkg, doc.Optional, goos, goarch)
	if len(want) == 0 {
		return nil
	}
	for _, p := range want {
		for _, at := range []string{filepath.Join(dir, "node_modules", p), filepath.Join(dir, "node_modules", pkg, "node_modules", p)} {
			if _, err := os.Stat(filepath.Join(at, "package.json")); err == nil {
				return nil
			}
		}
	}
	return fmt.Errorf("none of its %s/%s packages (%s) was installed: npm skips an optional dependency the registry does not have yet, so the release is not fully published",
		goos, goarch, strings.Join(want, ", "))
}

func npmPlatformPackages(pkg string, optional map[string]string, goos, goarch string) []string {
	system := map[string]string{"windows": "win32"}[goos]
	if system == "" {
		system = goos
	}
	arch := map[string]string{"amd64": "x64"}[goarch]
	if arch == "" {
		arch = goarch
	}
	var out []string
	for name := range optional {
		rest, ok := strings.CutPrefix(name, pkg+"-")
		if !ok {
			continue
		}
		parts := strings.Split(rest, "-")
		if strings.HasPrefix(parts[0], system) && slices.Contains(parts[1:], arch) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

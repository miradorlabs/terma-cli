package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestNpmPlatformPackages(t *testing.T) {
	copilot := map[string]string{}
	for _, p := range []string{"linux-x64", "linux-arm64", "linuxmusl-x64", "darwin-x64", "darwin-arm64", "win32-x64"} {
		copilot["@github/copilot-"+p] = "1.0.119"
	}
	codex := map[string]string{
		"@openai/codex-darwin-arm64": "npm:@openai/codex@0.173.0-darwin-arm64",
		"@openai/codex-linux-x64":    "npm:@openai/codex@0.173.0-linux-x64",
	}
	opencode := map[string]string{"@opencode/cli-darwin-x64": "2.4.3", "@opencode/cli-darwin-x64-baseline": "2.4.3", "@opencode/cli-darwin-arm64": "2.4.3"}
	gemini := map[string]string{"@lydell/node-pty-darwin-arm64": "1.1.0", "node-pty": "1.0.0"}
	for _, c := range []struct {
		name, pkg    string
		optional     map[string]string
		goos, goarch string
		want         []string
	}{
		{"copilot on a Mac", "@github/copilot", copilot, "darwin", "arm64", []string{"@github/copilot-darwin-arm64"}},
		{"copilot on Linux, glibc or musl", "@github/copilot", copilot, "linux", "amd64", []string{"@github/copilot-linux-x64", "@github/copilot-linuxmusl-x64"}},
		{"copilot on Windows", "@github/copilot", copilot, "windows", "amd64", []string{"@github/copilot-win32-x64"}},
		{"codex's aliased builds", "@openai/codex", codex, "linux", "amd64", []string{"@openai/codex-linux-x64"}},
		{"a baseline build counts", "@opencode/cli", opencode, "darwin", "amd64", []string{"@opencode/cli-darwin-x64", "@opencode/cli-darwin-x64-baseline"}},
		{"another package's prebuilds are no platform build", "@google/gemini-cli", gemini, "darwin", "arm64", nil},
		{"no optional dependencies", "@deepseek-ai/dsh", nil, "darwin", "arm64", nil},
	} {
		if got := npmPlatformPackages(c.pkg, c.optional, c.goos, c.goarch); !slices.Equal(got, c.want) {
			t.Errorf("%s: npmPlatformPackages = %v, want %v", c.name, got, c.want)
		}
	}
}

func writeNpmPackage(t *testing.T, dir, name string, optional map[string]string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"name": name, "optionalDependencies": optional})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name, "package.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNpmPlatformInstalled(t *testing.T) {
	optional := map[string]string{"@github/copilot-darwin-arm64": "1.0.119", "@github/copilot-linux-x64": "1.0.119"}
	for _, c := range []struct {
		name      string
		installed []string
		ok        bool
	}{
		{"the platform build skipped", nil, false},
		{"another platform's build alone", []string{"@github/copilot-linux-x64"}, false},
		{"the platform build hoisted", []string{"@github/copilot-darwin-arm64"}, true},
		{"the platform build nested", []string{"@github/copilot/node_modules/@github/copilot-darwin-arm64"}, true},
	} {
		dir := t.TempDir()
		modules := filepath.Join(dir, "node_modules")
		writeNpmPackage(t, modules, "@github/copilot", optional)
		for _, p := range c.installed {
			writeNpmPackage(t, modules, p, nil)
		}
		err := npmPlatformInstalled(dir, "@github/copilot", "darwin", "arm64")
		if (err == nil) != c.ok {
			t.Errorf("%s: npmPlatformInstalled = %v, want ok %v", c.name, err, c.ok)
		}
		if err != nil && !strings.Contains(err.Error(), "@github/copilot-darwin-arm64") {
			t.Errorf("%s: the error does not name the missing build: %v", c.name, err)
		}
	}
	if err := npmPlatformInstalled(t.TempDir(), "@github/copilot", "darwin", "arm64"); err == nil {
		t.Error("a package npm did not install passed")
	}
}

const fakeNpm = `#!/bin/sh
while [ "$1" != --prefix ]; do shift; done
dir=$2
spec=$3
version=${spec##*@}
pkg=${spec%@*}
mkdir -p "$dir/node_modules/$pkg" "$dir/node_modules/.bin"
printf '{"name":"%s","version":"%s","optionalDependencies":{"%s-%s":"%s"}}' "$pkg" "$version" "$pkg" "$FAKE_NPM_PLATFORM" "$version" >"$dir/node_modules/$pkg/package.json"
printf '#!/bin/sh\necho %s\n' "$version" >"$dir/node_modules/.bin/tool"
chmod +x "$dir/node_modules/.bin/tool"
echo install >>"$FAKE_NPM_LOG"
if [ -n "$FAKE_NPM_PUBLISHED" ]; then
	mkdir -p "$dir/node_modules/$pkg-$FAKE_NPM_PLATFORM"
	echo '{}' >"$dir/node_modules/$pkg-$FAKE_NPM_PLATFORM/package.json"
fi
`

func TestEnsureNpmBuildNeedsItsPlatformBuild(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake npm is a shell script")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(fakeNpm), 0o755); err != nil {
		t.Fatal(err)
	}
	versions := t.TempDir()
	log := filepath.Join(t.TempDir(), "npm.log")
	arch := map[string]string{"amd64": "x64"}[runtime.GOARCH]
	if arch == "" {
		arch = runtime.GOARCH
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TERMA_E2E_VERSIONS_DIR", versions)
	t.Setenv("FAKE_NPM_PLATFORM", runtime.GOOS+"-"+arch)
	t.Setenv("FAKE_NPM_LOG", log)
	t.Setenv("FAKE_NPM_PUBLISHED", "")
	ensure := ensureNpmBuild("zz", "@zz/cli", "tool")
	modules := filepath.Join(versions, "zz", "1.0.0", "node_modules")
	installs := func() int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "install")
	}

	if path, err := ensure("1.0.0"); err == nil {
		t.Fatalf("an install without its platform build succeeded: %s", path)
	} else if !strings.Contains(err.Error(), "@zz/cli-"+runtime.GOOS+"-"+arch) {
		t.Errorf("the install error does not name the missing build: %v", err)
	}
	if _, err := os.Stat(modules); !os.IsNotExist(err) {
		t.Errorf("the partial install was kept: %v", err)
	}

	t.Setenv("FAKE_NPM_PUBLISHED", "1")
	path, err := ensure("1.0.0")
	if err != nil {
		t.Fatalf("a whole install failed: %v", err)
	}
	if path != abs(filepath.Join(modules, ".bin", "tool")) {
		t.Errorf("path = %s", path)
	}
	if _, err := ensure("1.0.0"); err != nil || installs() != 2 {
		t.Errorf("a whole install was not reused: %v, %d installs", err, installs())
	}

	if err := os.RemoveAll(filepath.Join(modules, "@zz", "cli-"+runtime.GOOS+"-"+arch)); err != nil {
		t.Fatal(err)
	}
	if _, err := ensure("1.0.0"); err != nil || installs() != 3 {
		t.Errorf("a cached install without its platform build was not installed again: %v, %d installs", err, installs())
	}
}

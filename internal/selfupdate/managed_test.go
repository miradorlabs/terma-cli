package selfupdate

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// unixLayouts skips on Windows, where terma does not tell npm's layouts apart.
func unixLayouts(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix package-manager layouts")
	}
}

func executable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
}

// npmGlobal lays out npm's global install of terma in prefix, as `npm install -g` does: the
// package, its launcher and vendor binary, and prefix's bin/terma linked to the launcher. It
// returns the vendor binary.
func npmGlobal(t *testing.T, prefix string) string {
	t.Helper()
	pkg := filepath.Join(prefix, "lib", "node_modules", "@miradorlabs", "terma")
	executable(t, filepath.Join(pkg, "bin", "terma.js"))
	executable(t, filepath.Join(pkg, "vendor", "terma"))
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(pkg, "bin", "terma.js"), filepath.Join(prefix, "bin", "terma")); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(pkg, "vendor", "terma")
}

func TestManagedByUsesThePackageManagerThatOwnsTheBinary(t *testing.T) {
	unixLayouts(t)
	t.Setenv("PATH", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	brew := filepath.Join(root, "brew")
	executable(t, filepath.Join(brew, "bin", "brew"))
	npm := filepath.Join(root, "node")
	executable(t, filepath.Join(npm, "bin", "npm"))
	global, custom := npmGlobal(t, npm), npmGlobal(t, filepath.Join(root, "custom"))
	// A project's dependency in a folder named lib: its parent's bin/terma is no link to it.
	libProject := filepath.Join(root, "src", "lib", "node_modules", "@miradorlabs", "terma", "vendor", "terma")
	executable(t, libProject)
	executable(t, filepath.Join(root, "src", "bin", "terma"))

	for _, tc := range []struct {
		name, exe string
		manager   string
		argv      []string
		terma     string
		command   string
		project   string
	}{
		{"cask", filepath.Join(brew, "Caskroom", "terma", "1.0.0", "terma"), "Homebrew",
			[]string{filepath.Join(brew, "bin", "brew"), "upgrade", "--cask", "terma"}, filepath.Join(brew, "bin", "terma"), "", ""},
		{"formula", filepath.Join(brew, "Cellar", "terma", "1.0.0", "bin", "terma"), "Homebrew",
			[]string{filepath.Join(brew, "bin", "brew"), "upgrade", "terma"}, filepath.Join(brew, "bin", "terma"), "", ""},
		{"brew not found", filepath.Join(root, "elsewhere", "Caskroom", "terma", "1.0.0", "terma"), "Homebrew", nil, filepath.Join(root, "elsewhere", "bin", "terma"), "", ""},
		{"npm global", global, "npm",
			[]string{filepath.Join(npm, "bin", "npm"), "install", "--global", "--prefix", npm, "@miradorlabs/terma@~1.0"},
			global, "", ""},
		// A custom prefix keeps no npm of its own, and PATH has none here either.
		{"npm prefix without npm", custom, "npm", nil, custom, "", ""},
		{"npm project in a folder named lib", libProject, "npm", nil, libProject,
			"npm install @miradorlabs/terma@~1.0", filepath.Join(root, "src", "lib")},
		// A project's own dependency is upgraded in that project.
		{"npm project", filepath.Join(root, "app", "node_modules", "@miradorlabs", "terma", "vendor", "terma"), "npm", nil,
			filepath.Join(root, "app", "node_modules", "@miradorlabs", "terma", "vendor", "terma"),
			"npm install @miradorlabs/terma@~1.0", filepath.Join(root, "app")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, ok := ManagedBy(tc.exe, "1.0.0")
			if !ok || m.Name != tc.manager || !slices.Equal(m.Argv, tc.argv) || m.Terma != tc.terma || m.Project != tc.project {
				t.Fatalf("ManagedBy = %+v, %v", m, ok)
			}
			if tc.command != "" && m.Command != tc.command {
				t.Fatalf("command %q, want %q", m.Command, tc.command)
			}
			if tc.project == "" && m.Command == "" {
				t.Fatal("no command to name")
			}
		})
	}
	if m, ok := ManagedBy(filepath.Join(root, "bin", "terma"), "1.0.0"); ok {
		t.Fatalf("an install script's binary is not managed: %+v", m)
	}
}

// The npm on PATH is used only when the prefix has none, and always with that prefix.
func TestManagedByFallsBackToNpmOnPathForItsPrefix(t *testing.T) {
	unixLayouts(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "path")
	executable(t, filepath.Join(bin, "npm"))
	t.Setenv("PATH", bin)
	prefix := filepath.Join(root, "custom")
	m, ok := ManagedBy(npmGlobal(t, prefix), "1.0.0")
	want := []string{filepath.Join(bin, "npm"), "install", "--global", "--prefix", prefix, "@miradorlabs/terma@~1.0"}
	if !ok || !slices.Equal(m.Argv, want) {
		t.Fatalf("ManagedBy = %+v, %v", m, ok)
	}
}

func TestRefreshRunsOnceForEachNewerRelease(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if !NeedsRefresh(dir, "1.2.0") {
		t.Fatal("a machine never refreshed needs it")
	}
	if NeedsRefresh(dir, "dev") || NeedsRefresh(dir, "v0.0.2-11-g08c5516") {
		t.Fatal("a build that is not a release refreshes only when asked")
	}
	if err := SaveRefreshed(dir, "1.2.0"); err != nil {
		t.Fatal(err)
	}
	for version, want := range map[string]bool{"1.2.0": false, "1.1.9": false, "1.2.1": true, "2.0.0": true} {
		if got := NeedsRefresh(dir, version); got != want {
			t.Errorf("NeedsRefresh(%s) after 1.2.0 = %v, want %v", version, got, want)
		}
	}
	if err := SaveRefreshed(dir, "dev"); err != nil {
		t.Fatal(err)
	}
	if NeedsRefresh(dir, "1.2.0") {
		t.Fatal("a source build's refresh overwrote the release record")
	}
}

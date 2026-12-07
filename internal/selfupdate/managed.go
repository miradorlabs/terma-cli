package selfupdate

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

type Manager struct {
	Name    string
	Command string
	Argv    []string
	Terma   string
	Project string
	writes  []string
}

func ManagedBy(exe, version string) (Manager, bool) {
	return managedBy(exe, version, runtime.GOOS)
}

func managedBy(exe, version, goos string) (Manager, bool) {
	resolved := exe
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		resolved = r
	}
	return managedByResolved(exe, resolved, version, goos)
}

func managedByResolved(original, exe, version, goos string) (Manager, bool) {
	if procinfo.IsNixStorePathFor(goos, exe) {
		return Manager{Name: "Nix", Terma: original}, true
	}
	path := filepath.ToSlash(exe)
	for _, kind := range []struct{ dir, cask string }{{"/Caskroom/terma/", "--cask"}, {"/Cellar/terma/", ""}} {
		prefix, _, ok := strings.Cut(path, kind.dir)
		if !ok {
			continue
		}
		m := Manager{Name: "Homebrew", Command: "brew upgrade terma", Terma: filepath.FromSlash(prefix + "/bin/terma"),
			writes: []string{filepath.FromSlash(prefix + strings.TrimSuffix(kind.dir, "/")), filepath.FromSlash(prefix + "/bin")}}
		if brew := filepath.FromSlash(prefix + "/bin/brew"); isExecutable(brew) {
			m.Argv = []string{brew, "upgrade"}
			if kind.cask != "" {
				m.Argv = append(m.Argv, kind.cask)
			}
			m.Argv = append(m.Argv, "terma")
		}
		return m, true
	}
	if before, _, ok := strings.Cut(path, "/node_modules/@miradorlabs/terma/"); ok {
		spec := npmSpec(version)
		m := Manager{Name: "npm", Command: "npm install -g " + spec, Terma: exe}
		if goos == "windows" {
			return m, true
		}
		prefix, global := strings.CutSuffix(before, "/lib")
		if !global || !globalNpm(prefix, before) {
			m.Command, m.Project = "npm install "+spec, filepath.FromSlash(before)
			return m, true
		}
		npm := filepath.FromSlash(prefix + "/bin/npm")
		if !isExecutable(npm) {
			npm, _ = exec.LookPath("npm")
		}
		if npm != "" {
			m.Argv = []string{npm, "install", "--global", "--prefix", filepath.FromSlash(prefix), spec}
		}
		return m, true
	}
	return Manager{}, false
}

func globalNpm(prefix, lib string) bool {
	link, err := filepath.EvalSymlinks(filepath.FromSlash(prefix + "/bin/terma"))
	if err != nil {
		return false
	}
	launcher, err := filepath.EvalSymlinks(filepath.FromSlash(lib + "/node_modules/" + npmPackage + "/bin/terma.js"))
	return err == nil && link == launcher
}

const npmPackage = "@miradorlabs/terma"

func npmSpec(version string) string {
	if line := Line(version); line != "" {
		return npmPackage + "@~" + line
	}
	return npmPackage + "@latest"
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
}

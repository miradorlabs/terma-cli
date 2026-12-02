package selfupdate

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Manager is the package manager that owns an installation, which is upgraded through it.
type Manager struct {
	// Name is "Homebrew" or "npm".
	Name string
	// Command is the upgrade as the developer would type it.
	Command string
	// Argv runs the owning manager itself, not PATH's; empty when it cannot be found.
	Argv []string
	// Terma is where the upgraded binary is found afterwards.
	Terma string
	// Project is set for a project dependency: Command runs there, never by terma.
	Project string
	// writes are the directories a Homebrew upgrade writes in: where it keeps terma's
	// versions, and the bin its link is in.
	writes []string
}

// ManagedBy reports the package manager that owns the binary at exe, a terma at version, from
// its path, and for npm also the link its global install keeps (globalNpm).
func ManagedBy(exe, version string) (Manager, bool) {
	return managedBy(exe, version, runtime.GOOS)
}

// managedBy is ManagedBy on goos.
func managedBy(exe, version, goos string) (Manager, bool) {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	path := filepath.ToSlash(exe)
	for _, kind := range []struct{ dir, cask string }{{"/Caskroom/terma/", "--cask"}, {"/Cellar/terma/", ""}} {
		prefix, _, ok := strings.Cut(path, kind.dir)
		if !ok {
			continue
		}
		// The prefix's bin/terma is the link that moves to each new version.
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
		// On Windows terma neither runs npm nor tells the layouts apart.
		if goos == "windows" {
			return m, true
		}
		// Outside <prefix>/lib/node_modules it is a project's dependency, and its lockfile is
		// the project's; so it is too in a project folder named lib (globalNpm).
		prefix, global := strings.CutSuffix(before, "/lib")
		if !global || !globalNpm(prefix, before) {
			m.Command, m.Project = "npm install "+spec, filepath.FromSlash(before)
			return m, true
		}
		// `terma update` runs npm, in the developer's shell; the relay never does, and updates
		// a global install's binary in place (Install.CanUpdate). An explicit prefix makes a
		// PATH npm upgrade this copy, not another.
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

// globalNpm reports whether the package under <lib>/node_modules is npm's global install
// in prefix, lib's parent: npm links prefix's bin/terma to the package's launcher, which no
// project dependency that sits in a folder named lib has.
func globalNpm(prefix, lib string) bool {
	link, err := filepath.EvalSymlinks(filepath.FromSlash(prefix + "/bin/terma"))
	if err != nil {
		return false
	}
	launcher, err := filepath.EvalSymlinks(filepath.FromSlash(lib + "/node_modules/" + npmPackage + "/bin/terma.js"))
	return err == nil && link == launcher
}

// npmPackage is terma's npm package.
const npmPackage = "@miradorlabs/terma"

// npmSpec is the package at the newest release of version's line (@~0.3), never npm's latest,
// which may be of a later line (Line); latest only for a version that names no line.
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

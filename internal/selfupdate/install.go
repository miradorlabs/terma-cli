package selfupdate

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type Install struct {
	Exe     string
	Method  string
	Manager Manager
	goos    string
	writes  []string
}

func InstallOf(exe, version string) Install {
	return InstallOn(exe, version, runtime.GOOS)
}

func InstallOn(exe, version, goos string) Install {
	i := Install{Exe: exe, goos: goos}
	m, managed := managedBy(exe, version, goos)
	switch {
	case !IsRelease(version):
		i.Method = semconv.TermaInstallMethodSource
	case exe == "":
	case !managed:
		i.Method, i.writes = semconv.TermaInstallMethodScript, inPlace(exe)
	case m.Name == "Nix":
		i.Method, i.Manager = semconv.TermaInstallMethodNix, m
	case m.Name == "Homebrew":
		i.Method, i.Manager, i.writes = semconv.TermaInstallMethodHomebrew, m, m.writes
	case m.Project != "":
		i.Method, i.Manager = semconv.TermaInstallMethodNpmProject, m
	default:
		i.Method, i.Manager, i.writes = semconv.TermaInstallMethodNpm, m, inPlace(exe)
	}
	return i
}

func inPlace(exe string) []string {
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return []string{filepath.Dir(exe)}
}

func (i Install) Automatic(p Preferences, getenv func(string) string) string {
	switch {
	case !i.updatable():
		return semconv.TermaUpdateAutoUnsupported
	case !p.Auto || OptedOut(getenv):
		return semconv.TermaUpdateAutoOff
	}
	return semconv.TermaUpdateAutoOn
}

func (i Install) CanUpdate() bool {
	if i.Exe == "" || i.goos == "windows" {
		return false
	}
	switch i.Method {
	case semconv.TermaInstallMethodScript, semconv.TermaInstallMethodNpm:
		return true
	case semconv.TermaInstallMethodHomebrew:
		return len(i.Manager.Argv) > 0
	}
	return false
}

func (i Install) throughHomebrew() bool {
	return i.Method == semconv.TermaInstallMethodHomebrew
}

func (i Install) through() string {
	if i.throughHomebrew() {
		return i.Manager.Name
	}
	return ""
}

func (i Install) updatable() bool {
	return i.CanUpdate() && !slices.ContainsFunc(i.writes, procinfo.WriteDenied)
}

func (i Install) Terma() string {
	if i.Manager.Terma != "" {
		return i.Manager.Terma
	}
	return i.Exe
}

func OptedOut(getenv func(string) string) bool {
	return getenv("CI") != "" || getenv("TERMA_NO_UPDATE_CHECK") == "1"
}

func (i Install) installedAt() time.Time {
	path := i.Terma()
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if i.throughHomebrew() {
		path = filepath.Dir(path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

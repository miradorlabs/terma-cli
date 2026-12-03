package doctor

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/shellrc"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func WellKnownBinDirs() []string {
	dirs := []string{"/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"), filepath.Join(home, "go", "bin"))
	}
	if gopath := os.Getenv("GOPATH"); gopath != "" {
		dirs = append(dirs, filepath.Join(filepath.SplitList(gopath)[0], "bin"))
	}
	return dirs
}

func otherTermas(primary string, binDirs []string) []string {
	want, err := installedBinaryDigest(primary)
	if err != nil {
		return nil
	}
	primaryInfo, _ := os.Stat(primary)
	name := "terma"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	var out []string
	seen := map[string]bool{}
	for _, dir := range append(filepath.SplitList(os.Getenv("PATH")), binDirs...) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() || runtime.GOOS != "windows" && info.Mode()&0o111 == 0 || os.SameFile(info, primaryInfo) {
			continue
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil || seen[resolved] {
			continue
		}
		seen[resolved] = true
		if got, err := installedBinaryDigest(candidate); err != nil || got == want {
			continue
		}
		out = append(out, output.TildePath(candidate)+" (installed "+info.ModTime().Format("2006-01-02 15:04")+")")
	}
	return out
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var npmLauncherDigests = map[string]bool{
	"a90d18d5df9946c37f39c80fe34f178202a1f65bf58abffaf0eb1f6f4f15cedb": true,
	"48e57926316e12bfed1500041467fa10d9e0500cdaed0515975c0b2ae389360a": true,
	"975549f919c46f30bb1d9fa0e8f7b6b4d52b8add1ef8a066c17842830a92702b": true,
}

func InstalledBinary(path string) string {
	if runtime.GOOS == "windows" {
		return path
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !strings.HasSuffix(filepath.ToSlash(resolved), "/node_modules/@miradorlabs/terma/bin/terma.js") {
		return path
	}
	if digest, err := fileDigest(resolved); err != nil || !npmLauncherDigests[digest] {
		return path
	}
	vendor := filepath.Clean(filepath.Join(filepath.Dir(resolved), "..", "vendor", "terma"))
	info, err := os.Stat(vendor)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return path
	}
	return vendor
}

func installedBinaryDigest(path string) (string, error) {
	return fileDigest(InstalledBinary(path))
}

func AddToPathCommand(dir string) string {
	rc, ok := shellrc.ShellRC()
	if !ok {
		return `export PATH="` + dir + `:$PATH"`
	}
	line := rc.PathLine(dir)
	if rc.Shell == "fish" {
		return line
	}
	quoted := "'" + strings.ReplaceAll(line, "'", `'\''`) + "'"
	var command strings.Builder
	for _, path := range rc.Paths {
		command.WriteString("echo " + quoted + " >> " + shellPath(path) + " && ")
	}
	return command.String() + ReloadCommand(shellPath(rc.Paths[0]))
}

func shellPath(path string) string {
	const plain = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-~"
	if short := output.TildePath(path); !strings.ContainsFunc(short, func(r rune) bool { return !strings.ContainsRune(plain, r) }) {
		return short
	}
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}

func BinaryCheck(exe, hookExe string, binDirs []string) Check {
	return binaryCheckFor(runtime.GOOS, exe, hookExe, binDirs)
}

func binaryCheckFor(goos, exe, hookExe string, binDirs []string) Check {
	if procinfo.IsNixStorePathFor(goos, hookExe) {
		return Check{Status: Warn,
			Detail: "terma runs from a Nix store path (" + output.TildePath(hookExe) + ") that garbage collection can remove, breaking the machine-wide hooks, the repositories' git hooks, the agents' telemetry configuration and the relay service",
			Fix:    "install terma into your Nix profile or Home Manager configuration, then run terma setup"}
	}
	path, err := exec.LookPath("terma")
	if err != nil {
		return Check{Status: Pass, Detail: "not on PATH; the machine-wide hooks run terma by the full path setup wrote into them"}
	}
	if current, err := fileDigest(exe); err == nil {
		if installed, err := installedBinaryDigest(path); err == nil && current != installed {
			return Check{Status: Warn,
				Detail: "PATH finds another build at " + output.TildePath(path) + binaryBuildLabel(path) + ".",
				Fix:    "Put this build first on PATH.\n`" + AddToPathCommand(filepath.Dir(pathTarget(goos, exe, hookExe))) + "`"}
		}
	}
	if others := otherTermas(path, binDirs); len(others) > 0 {
		return Check{Status: Warn,
			Detail: path + binaryBuildLabel(path) + "; a different build is also installed: " + strings.Join(others, ", "),
			Fix:    "replace or remove the other copy — an agent started outside this shell (from the Dock, an IDE) can resolve `terma` to it"}
	}
	return Check{Status: Pass, Detail: path + binaryBuildLabel(path)}
}

func pathTarget(goos, exe, hookExe string) string {
	if hookExe != "" && procinfo.IsNixStorePathFor(goos, exe) {
		return hookExe
	}
	return exe
}

func binaryBuildLabel(path string) string {
	info, err := buildinfo.ReadFile(InstalledBinary(path))
	if err != nil {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" && setting.Value != "" {
			return " (build " + setting.Value[:min(7, len(setting.Value))] + ")"
		}
	}
	if info.Main.Version != "" && info.Main.Version != "(devel)" {
		return " (" + info.Main.Version + ")"
	}
	return ""
}

func ReloadCommand(file string) string {
	switch filepath.Base(os.Getenv("SHELL")) {
	case "zsh", "bash", "fish":
		return "source " + file
	}
	return ". " + file
}

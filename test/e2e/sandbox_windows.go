//go:build windows

package e2e

import (
	"os"
	"path/filepath"
	"strings"
)

var systemPath []string

var hostVars = []string{"SystemRoot", "windir", "ComSpec", "PATHEXT", "SystemDrive", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432",
	"CommonProgramFiles", "ProgramData", "PROCESSOR_ARCHITECTURE", "NUMBER_OF_PROCESSORS", "OS", "PSModulePath"}

func hostEnv(home string) []string {
	env := []string{"USERPROFILE=" + home, "APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir()}
	for _, name := range hostVars {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	for _, dir := range []string{"Roaming", "Local"} {
		_ = os.MkdirAll(filepath.Join(home, "AppData", dir), 0o755)
	}
	return env
}

func exeName(name string) string { return name + ".exe" }

func npmShim(name string) string { return name + ".cmd" }

func linkBinary(target, dir, name string) error {
	ext := strings.ToLower(filepath.Ext(target))
	if ext == ".cmd" || ext == ".bat" {
		return os.WriteFile(filepath.Join(dir, name+".cmd"), []byte("@\""+target+"\" %*\r\n"), 0o755)
	}
	if ext == "" {
		ext = ".exe"
	}
	link := filepath.Join(dir, name+ext)
	if _, err := os.Lstat(link); err == nil {
		return nil
	}
	if err := os.Symlink(target, link); err == nil {
		return nil
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	return os.WriteFile(link, data, 0o755)
}

func (sb *Sandbox) writeShim() {}

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func envDump(path string) string {
	return "[IO.File]::WriteAllLines(" + psQuote(path) + ", [string[]](Get-ChildItem env: | ForEach-Object { $_.Name + '=' + $_.Value }))"
}

func printJoined(head, tail string) string {
	return "Write-Output (" + psQuote(head) + " + " + psQuote(tail) + ")"
}

func printWord(word string) string { return "Write-Output " + word }

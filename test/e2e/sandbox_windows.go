//go:build windows

package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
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

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func envDump(path string) string {
	return "[IO.File]::WriteAllLines(" + psQuote(path) + ", [string[]](Get-ChildItem env: | ForEach-Object { $_.Name + '=' + $_.Value }))"
}

func printJoined(head, tail string) string {
	return "Write-Output (" + psQuote(head) + " + " + psQuote(tail) + ")"
}

func printWord(word string) string { return "Write-Output " + word }

const shimConfig = "terma-shim.json"

type termaShim struct {
	Terma    string `json:"terma"`
	Payloads string `json:"payloads"`
}

func (sb *Sandbox) writeShim() {
	self, err := os.Executable()
	if err != nil || sb.Terma == "" {
		return
	}
	dir := filepath.Join(sb.Dir, "path")
	cfg, _ := json.Marshal(termaShim{Terma: sb.Terma, Payloads: sb.payloadDir()})
	if os.WriteFile(filepath.Join(dir, shimConfig), cfg, 0o600) != nil {
		return
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return
	}
	_ = replaceExecutable(filepath.Join(dir, "terma.exe"), data)
}

func replaceExecutable(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	if os.Rename(tmp, path) == nil {
		return nil
	}
	if err := os.Rename(path, fmt.Sprintf("%s.%d.old", path, time.Now().UnixNano())); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func runAsTermaShim() {
	self, err := os.Executable()
	if err != nil || !strings.EqualFold(filepath.Base(self), "terma.exe") {
		return
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(self), shimConfig))
	if err != nil {
		return
	}
	var cfg termaShim
	if json.Unmarshal(data, &cfg) != nil || cfg.Terma == "" {
		return
	}
	args := os.Args[1:]
	var stdin io.Reader = os.Stdin
	if len(args) >= 2 && args[0] == "hook" {
		event := args[1]
		if event == "--user" && len(args) >= 3 {
			event = args[2]
		}
		payload, _ := io.ReadAll(os.Stdin)
		_ = os.MkdirAll(cfg.Payloads, 0o755)
		_ = os.WriteFile(filepath.Join(cfg.Payloads, fmt.Sprintf("%d-%s.json", time.Now().UnixNano(), event)), payload, 0o644)
		stdin = bytes.NewReader(payload)
	}
	cmd := exec.Command(cfg.Terma, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		os.Exit(exit.ExitCode())
	case err != nil:
		os.Exit(1)
	}
	os.Exit(0)
}

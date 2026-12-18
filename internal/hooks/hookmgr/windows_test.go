//go:build windows

package hookmgr

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if out := os.Getenv("TERMA_STUB_OUT"); out != "" {
		in, _ := io.ReadAll(os.Stdin)
		_ = os.WriteFile(out, []byte(strings.Join(os.Args[1:], " ")+"\n"+string(in)), 0o600)
		_ = os.WriteFile(out+".env", []byte(os.Getenv("TERMA_CONFIG_DIR")), 0o600)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func codexShells(t *testing.T) map[string]func(line string) *exec.Cmd {
	t.Helper()
	shells := map[string]func(string) *exec.Cmd{
		"cmd": func(line string) *exec.Cmd {
			comspec := os.Getenv("COMSPEC")
			c := exec.Command(comspec)
			c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + comspec + `" /C "` + line + `"`}
			return c
		},
	}
	for _, ps := range []string{"powershell", "pwsh"} {
		path, err := exec.LookPath(ps)
		if err != nil {
			if ps == "powershell" {
				t.Fatal(err)
			}
			t.Logf("%s: not installed", ps)
			continue
		}
		shells[ps] = func(line string) *exec.Cmd { return exec.Command(path, "-NoProfile", "-Command", line) }
	}
	return shells
}

func TestWindowsHookCommandRunsUnderCodexShells(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "Jo O'Neil (dev) é")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	terma := filepath.Join(dir, "terma.exe")
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(terma, data, 0o755); err != nil {
		t.Fatal(err)
	}
	const payload = `{"session_id":"s-1","hook_event_name":"Stop"}`

	for name, shell := range codexShells(t) {
		t.Run(name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "stub.out")
			t.Setenv("TERMA_STUB_OUT", out)

			line, ok := WindowsHookCommand(SystemCmd(), UserHookCommand(terma)("codex-stop"))
			if !ok {
				t.Fatal("no Windows command")
			}
			c := shell(line)
			c.Stdin = strings.NewReader(payload)
			var output bytes.Buffer
			c.Stdout, c.Stderr = &output, &output
			start := time.Now()
			if err := c.Run(); err != nil {
				t.Fatalf("%v: %s", err, output.String())
			}
			t.Logf("ran terma in %v", time.Since(start))
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatalf("terma did not run: %v; output %q", err, output.String())
			}
			args, stdin, _ := strings.Cut(string(got), "\n")
			if strings.TrimSuffix(args, " `") != "hook --user codex-stop" || stdin != payload {
				t.Fatalf("terma got %q", got)
			}

			gone, _ := WindowsHookCommand(SystemCmd(), UserHookCommand(filepath.Join(dir, "gone.exe"))("codex-stop"))
			c = shell(gone)
			c.Stdin = strings.NewReader(payload)
			output.Reset()
			c.Stdout, c.Stderr = &output, &output
			if err := c.Run(); err != nil || output.Len() > 0 {
				t.Fatalf("with terma gone: %v, output %q", err, output.String())
			}
		})
	}
}

func TestCmdWrapRunsUnderCmd(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "Jo O'Neil (dev) é")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	terma := filepath.Join(dir, "terma.exe")
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(terma, data, 0o755); err != nil {
		t.Fatal(err)
	}
	const payload = `{"conversationId":"c-1","hook_event_name":"Stop"}`
	comspec := os.Getenv("COMSPEC")
	run := func(line string) (string, error) {
		c := exec.Command(comspec)
		c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `"` + comspec + `" /d /s /c "` + line + `"`}
		c.Stdin = strings.NewReader(payload)
		var output bytes.Buffer
		c.Stdout, c.Stderr = &output, &output
		err := c.Run()
		return output.String(), err
	}

	out := filepath.Join(t.TempDir(), "stub.out")
	t.Setenv("TERMA_STUB_OUT", out)
	line, ok := CmdWrap(UserHookCommand(terma)("antigravity-stop"))
	if !ok {
		t.Fatal("no cmd line")
	}
	if output, err := run(line); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("terma did not run: %v", err)
	}
	if args, stdin, _ := strings.Cut(string(got), "\n"); args != "hook --user antigravity-stop" || stdin != payload {
		t.Fatalf("terma got %q", got)
	}

	gone, _ := CmdWrap(UserHookCommand(filepath.Join(dir, "gone.exe"))("antigravity-stop"))
	if output, err := run(gone); err != nil || output != "" {
		t.Fatalf("with terma gone: %v, output %q", err, output)
	}
}

func TestCmdBareWrapRunsUnderCmdWithItsQuotesEscaped(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "terma-dév")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	terma := filepath.Join(dir, "terma.exe")
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(terma, data, 0o755); err != nil {
		t.Fatal(err)
	}
	const payload = `{"session_id":"s-1","hook_event_name":"Stop"}`
	configDir := filepath.Join(t.TempDir(), "José O'Neil", "terma")
	run := func(line string) (string, error) {
		c := exec.Command(os.Getenv("COMSPEC"), "/d", "/c", line)
		c.Stdin = strings.NewReader(payload)
		c.Env = append(os.Environ(), "TERMA_CONFIG_DIR=")
		var output bytes.Buffer
		c.Stdout, c.Stderr = &output, &output
		err := c.Run()
		return output.String(), err
	}

	out := filepath.Join(t.TempDir(), "stub.out")
	t.Setenv("TERMA_STUB_OUT", out)
	line, ok := CmdBareWrap(UserHookCommandIn(terma, map[string]string{envConfigDir: configDir})("muse-stop"))
	if !ok {
		t.Fatal("no bare cmd line")
	}
	if output, err := run(line); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("terma did not run: %v", err)
	}
	if args, stdin, _ := strings.Cut(string(got), "\n"); args != "hook --user muse-stop" || stdin != payload {
		t.Fatalf("terma got %q", got)
	}
	if env, _ := os.ReadFile(out + ".env"); string(env) != configDir {
		t.Fatalf("terma got TERMA_CONFIG_DIR=%q, want %q", env, configDir)
	}

	gone, _ := CmdBareWrap(UserHookCommand(filepath.Join(dir, "gone.exe"))("muse-stop"))
	if output, err := run(gone); err != nil || output != "" {
		t.Fatalf("with terma gone: %v, output %q", err, output)
	}
}

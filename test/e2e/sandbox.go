package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

var exec_LookPath = exec.LookPath

type Mode int

const (
	Isolated Mode = iota
	RealLogin
)

type Sandbox struct {
	account           *Account
	T                 *testing.T
	Mode              Mode
	Dir               string
	Home              string
	TermaConfig       string
	ClaudeConfig      string
	CodexHome         string
	Repo              string
	Terma             string
	Receiver          *Receiver
	ProjectID         string
	Repositories      []string
	OtherOrganization []string
	DefaultProject    string
	GlobalDefault     bool
	noDefault         bool
	RendererMarker    string
	Claude            Binary
	Codex             Binary
	ClaudeBaseURL     string
	ExcludeContent    bool

	claudeDirect, codexDirect bool
	WorkDir                   string
	CodexHooksUntrusted       bool
	ExtraEnv                  []string
	SetupAgents               []string
	RelayAgents               []string
	cleanRoom                 bool
	relayed                   bool
	serviceRelay              bool
	stopService               func()
	relayAddr                 string
	codexTrusted              map[string]bool
	codexTrustWithdrawn       int
}

type Option func(*Sandbox)

func WithClaude(b Binary) Option { return func(sb *Sandbox) { sb.Claude = b } }

func WithCodex(b Binary) Option { return func(sb *Sandbox) { sb.Codex = b } }

func CleanRoom() Option { return func(sb *Sandbox) { sb.cleanRoom = true } }

func cleanRoomShell() string {
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	return "/bin/bash"
}

func WithProject(id string) Option { return func(sb *Sandbox) { sb.ProjectID = id } }

func WithRepositories(repos ...string) Option {
	return func(sb *Sandbox) { sb.Repositories = repos }
}

func WithOtherOrganization(repos ...string) Option {
	return func(sb *Sandbox) { sb.OtherOrganization = repos }
}

func WithGlobalDefault() Option { return func(sb *Sandbox) { sb.GlobalDefault = true } }

func WithoutDefaultProject() Option { return func(sb *Sandbox) { sb.noDefault = true } }

const setupHarnesses = "claude,codex"

func (sb *Sandbox) setupList() string {
	return strings.Join(append([]string{setupHarnesses}, sb.SetupAgents...), ",")
}

const (
	liveKey = "ter_srv_00000000000000000000000000000000"
)

func Enabled() bool { return os.Getenv("TERMA_E2E") == "1" }

func New(t *testing.T, mode Mode, opts ...Option) *Sandbox {
	t.Helper()
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	dir := t.TempDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	sb := &Sandbox{T: t, Mode: mode, Dir: dir, ProjectID: "proj_live", DefaultProject: "proj_default",
		Home: filepath.Join(dir, "home"), TermaConfig: filepath.Join(dir, "terma"),
		ClaudeConfig: filepath.Join(dir, "claude"), CodexHome: filepath.Join(dir, "codex"),
		Repo: filepath.Join(dir, "repo"), RendererMarker: "LIVE-RENDERER",
		Claude: Binary{Harness: "claude", Path: "claude"}, Codex: Binary{Harness: "codex", Path: "codex"},
		Repositories: []string{"github.com/acme/repo"}}
	for _, o := range opts {
		o(sb)
	}
	if sb.cleanRoom {
		sb.TermaConfig = ""
	} else {
		terma := os.Getenv("TERMA_E2E_BINARY")
		if terma == "" {
			terma = "terma"
		}
		p, err := exec.LookPath(terma)
		if err != nil {
			t.Fatalf("terma binary not found (%s); run make build", terma)
		}
		sb.Terma = p
	}
	for _, d := range []string{sb.Home, sb.TermaConfig, sb.ClaudeConfig, sb.CodexHome, sb.Repo} {
		if d == "" {
			continue
		}
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if !sb.cleanRoom {
		sb.Receiver = StartReceiver(t)
	}

	sb.git("init", "-q", "-b", "main")
	sb.git("config", "user.email", "live@terma.test")
	sb.git("config", "user.name", "Terma Live")
	sb.git("config", "commit.gpgsign", "false")
	sb.git("remote", "add", "origin", "https://github.com/acme/repo.git")
	sb.write("README.md", "live sandbox\n")
	sb.git("add", "README.md")
	sb.git("commit", "-q", "-m", "init")

	settings := map[string]any{}
	if !sb.cleanRoom {
		renderer := filepath.Join(dir, "renderer.sh")
		sb.writeAbs(renderer, "#!/bin/sh\nprintf '"+sb.RendererMarker+" %s' \"${COLUMNS:-0}\"\n")
		_ = os.Chmod(renderer, 0o755)
		settings["statusLine"] = map[string]any{"type": "command", "command": renderer, "padding": 0}
	}
	raw, _ := json.MarshalIndent(settings, "", "  ")
	sb.writeAbs(filepath.Join(sb.ClaudeConfig, "settings.json"), string(raw)+"\n")
	state := map[string]any{"hasCompletedOnboarding": true, "theme": "dark", "numStartups": 5,
		"projects": map[string]any{sb.Repo: map[string]any{"hasTrustDialogAccepted": true, "allowedTools": []string{}}}}
	raw, _ = json.MarshalIndent(state, "", "  ")
	sb.writeAbs(filepath.Join(sb.ClaudeConfig, ".claude.json"), string(raw)+"\n")
	if sb.cleanRoom {
		return sb
	}

	sb.terma(sb.Repo, "config", "set", "--otlp-url", sb.Receiver.URL())
	sb.StartAccount()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sb.relayAddr = ln.Addr().String()
	_ = ln.Close()
	t.Cleanup(sb.StopRelay)
	if sb.noDefault {
		return sb
	}
	sb.Setup(nil, "--project", sb.ProjectID, "--harness", setupHarnesses)
	sb.Receiver.Reset()
	return sb
}

func (sb *Sandbox) Setup(env []string, args ...string) string {
	t := sb.T
	t.Helper()
	out, err := sb.trySetup(env, args...)
	if err != nil {
		t.Fatalf("terma setup %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (sb *Sandbox) trySetup(env []string, args ...string) (string, error) {
	t := sb.T
	t.Helper()
	shim := filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "terma")
	data, err := os.ReadFile(sb.Terma)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim+".tmp", data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(shim+".tmp", shim); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	base := []string{"setup", "--yes", "--no-browser", "--insecure-storage", "--relay-service", "off", "--relay-addr", sb.relayAddr}
	if len(sb.OtherOrganization) > 0 && !slices.Contains(args, "--project") {
		base = append(base, "--project", sb.ProjectID)
	}
	cmd := exec.CommandContext(ctx, shim, append(base, args...)...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = sb.Repo
	cmd.Env = append(sb.termaEnv(), env...)
	out, err := cmd.CombinedOutput()
	sb.writeShim()
	if err != nil {
		return string(out), err
	}
	if sb.waitRelay(5 * time.Second) {
		sb.StopRelay()
	}
	return string(out), nil
}

func (sb *Sandbox) Delivered(name, session string, timeout time.Duration) []LogRecord {
	return sb.Receiver.WaitLogs(timeout, func(l LogRecord) bool {
		return l.Resource["service.name"] == "terma-cli" && l.EventName == name &&
			(session == "" || l.Attrs["session.id"] == session)
	})
}

func (sb *Sandbox) RouteClaude() {
	sb.T.Helper()
	if sb.Mode != Isolated {
		sb.T.Fatal("RouteClaude needs an isolated sandbox")
	}
	sb.UseRelay(RelayOptions{Start: true, Content: !sb.ExcludeContent})
	if user, err := os.ReadFile(filepath.Join(sb.ClaudeConfig, "settings.json")); err != nil || !bytes.Contains(user, []byte(sb.relayAddr)) {
		sb.T.Fatalf("Claude Code does not export to the relay (%s): %v\n%s", sb.relayAddr, err, user)
	}
}

func (sb *Sandbox) workDir() string {
	if sb.WorkDir != "" {
		return sb.WorkDir
	}
	return sb.Repo
}

func (sb *Sandbox) claudeLauncher() string {
	return sb.Claude.Path
}

func (sb *Sandbox) termaEnv() []string {
	return append(append(sb.baseEnv(), sb.termaConfigEnv()...), "CLAUDE_CONFIG_DIR="+sb.ClaudeConfig, "CODEX_HOME="+sb.CodexHome)
}

func (sb *Sandbox) termaConfigEnv() []string {
	if sb.TermaConfig == "" {
		return nil
	}
	return []string{"TERMA_CONFIG_DIR=" + sb.TermaConfig}
}

func (sb *Sandbox) gitConfigGlobal() string { return filepath.Join(sb.Dir, "gitconfig") }

func (sb *Sandbox) baseEnv() []string {
	path := sb.binDir()
	if sb.Terma != "" {
		path += filepath.Dir(sb.Terma) + ":"
	}
	path += "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	for p := range strings.SplitSeq(os.Getenv("PATH"), ":") {
		if p != "" && !strings.Contains(path, p) {
			path += ":" + p
		}
	}
	var env []string
	if sb.Mode == RealLogin {
		for _, kv := range os.Environ() {
			key, _, _ := strings.Cut(kv, "=")
			switch {
			case key == "CLAUDECODE", strings.HasPrefix(key, "CLAUDE_CODE_"), key == "CLAUDE_CONFIG_DIR",
				strings.HasPrefix(key, "ANTHROPIC_"), strings.HasPrefix(key, "TERMA_"), strings.HasPrefix(key, "OTEL_"),
				key == "PATH", key == "TERM", key == "COLORTERM":
				continue
			}
			env = append(env, kv)
		}
	} else {
		env = []string{"HOME=" + sb.Home, "LANG=en_US.UTF-8", "TMPDIR=" + os.TempDir()}
		switch {
		case sb.cleanRoom:
			env = append(env, "SHELL="+cleanRoomShell())
		case runtime.GOOS == "darwin":
			env = append(env, "SHELL=/bin/zsh")
		}
	}
	env = append(env, "PATH="+path, "TERM=xterm-256color", "COLORTERM=truecolor",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+sb.gitConfigGlobal())
	if sb.cleanRoom {
		return append(env, sb.ExtraEnv...)
	}
	env = append(env, "TERMA_RELAY_SERVICE=0")
	if v := os.Getenv("TERMA_ENV"); v != "" {
		env = append(env, "TERMA_ENV="+v)
	}
	return append(env, sb.ExtraEnv...)
}

func (sb *Sandbox) binDir() string {
	dir := filepath.Join(sb.Dir, "path")
	if _, err := os.Stat(dir); err != nil {
		_ = os.MkdirAll(dir, 0o755)
		for _, b := range []Binary{sb.Claude, sb.Codex} {
			if b.Path != "" && filepath.IsAbs(b.Path) {
				_ = os.Symlink(b.Path, filepath.Join(dir, b.Harness))
			}
		}
		if !sb.cleanRoom {
			_ = os.MkdirAll(sb.payloadDir(), 0o755)
			sb.writeShim()
		}
	}
	return dir + ":"
}

func (sb *Sandbox) writeShim() {
	shim := "#!/bin/sh\n" +
		"# Records a hook's stdin, then runs terma with it. Written by the live suite.\n" +
		"if [ \"$1\" = hook ]; then\n" +
		"  e=\"$2\"; [ \"$e\" = --user ] && e=\"$3\"\n" +
		"  f=\"" + sb.payloadDir() + "/$(date +%s%N)-$e.json\"\n" +
		"  cat > \"$f\"\n" +
		"  exec \"" + sb.Terma + "\" \"$@\" < \"$f\"\n" +
		"fi\n" +
		"exec \"" + sb.Terma + "\" \"$@\"\n"
	path := filepath.Join(sb.Dir, "path", "terma")
	_ = os.WriteFile(path+".tmp", []byte(shim), 0o755)
	_ = os.Rename(path+".tmp", path)
}

func (sb *Sandbox) payloadDir() string { return filepath.Join(sb.Dir, "hook-payloads") }

func (sb *Sandbox) HookPayloads(event string) []map[string]any {
	matches, _ := filepath.Glob(filepath.Join(sb.payloadDir(), "*-"+event+".json"))
	var out []map[string]any
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil || len(bytes.TrimSpace(data)) == 0 {
			continue
		}
		var v map[string]any
		if json.Unmarshal(data, &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

func (sb *Sandbox) terma(dir string, args ...string) string {
	sb.T.Helper()
	return sb.termaWith(nil, dir, args...)
}

func (sb *Sandbox) termaWith(env []string, dir string, args ...string) string {
	sb.T.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sb.Terma, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = dir
	cmd.Env = append(sb.termaEnv(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		sb.T.Fatalf("terma %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (sb *Sandbox) git(args ...string) string {
	sb.T.Helper()
	return sb.gitIn(sb.Repo, args...)
}

func (sb *Sandbox) gitIn(dir string, args ...string) string {
	sb.T.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(sb.baseEnv(), sb.termaConfigEnv()...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		sb.T.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func (sb *Sandbox) write(rel, content string) { sb.writeAbs(filepath.Join(sb.Repo, rel), content) }

func (sb *Sandbox) writeAbs(path, content string) {
	sb.T.Helper()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		sb.T.Fatal(err)
	}
}

func (sb *Sandbox) Commit(message string) string {
	sb.T.Helper()
	sb.git("add", "-A")
	cmd := exec.Command("git", "commit", "-q", "-m", message)
	cmd.Dir = sb.Repo
	cmd.Env = append(sb.baseEnv(), sb.termaConfigEnv()...)
	if out, err := cmd.CombinedOutput(); err != nil {
		sb.T.Fatalf("git commit: %v\n%s", err, out)
	}
	return sb.git("log", "-1", "--format=%B")
}

func Version(binary string) string {
	out, err := exec.CommandContext(context.Background(), binary, "--version").Output()
	if err != nil {
		return "not installed"
	}
	line, _, _ := bytes.Cut(bytes.TrimSpace(out), []byte("\n"))
	return string(line)
}

const scenarioTimeout = 3 * time.Minute

func fatalf(t *testing.T, format string, a ...any) {
	t.Helper()
	t.Fatalf(format, a...)
}

var _ = fmt.Sprintf

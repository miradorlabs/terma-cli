package e2e

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/websocket"
)

const t3Package = "t3"

func forEachT3(t *testing.T, run func(t *testing.T, b Binary)) {
	t.Helper()
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	skipUnlessSelected(t, "t3")
	var builds []Binary
	var rest []string
	for part := range strings.SplitSeq(cmp.Or(os.Getenv("TERMA_E2E_T3_VERSIONS"), "installed"), ",") {
		if strings.TrimSpace(part) != "installed" {
			rest = append(rest, part)
			continue
		}
		if path, err := exec_LookPath("t3"); err == nil {
			builds = append(builds, Binary{Harness: "t3", Version: t3Version(path), Path: path, Installed: true})
		}
	}
	if len(rest) > 0 {
		builds = append(builds, resolve(t, "t3", strings.Join(rest, ","), func() ([]string, error) { return npmReleases(t3Package) }, ensureNpmBuild("t3", t3Package, "t3"))...)
	}
	if len(builds) == 0 {
		Record(t.Name(), "not run", "t3 is not installed")
		t.Skip("t3 is not installed")
	}
	for _, b := range builds {
		t.Run(b.Label(), func(t *testing.T) { scenarioOfBuild(t, b); run(t, b) })
	}
}

func t3Version(launcher string) string {
	real, err := filepath.EvalSymlinks(launcher)
	if err != nil {
		return "unknown"
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(real), "..", "package.json"))
	if err != nil {
		return "unknown"
	}
	var pkg struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(data, &pkg)
	return pkg.Version
}

type T3 struct {
	t          *testing.T
	sb         *Sandbox
	url        string
	token      string
	env        []string
	bin        string
	base       string
	cmd        *exec.Cmd
	out        t3Output
	once       sync.Once
	apiVersion string
}

func (sb *Sandbox) StartT3(b Binary, env ...string) *T3 {
	t := sb.T
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	x := &T3{t: t, sb: sb, url: fmt.Sprintf("http://127.0.0.1:%d", port), bin: b.Path, base: filepath.Join(sb.Dir, "t3")}
	x.env = append(append(sb.termaEnv(), "SHELL="+sb.t3Shell(), "T3CODE_HOME="+x.base, "T3CODE_TELEMETRY_ENABLED=false"), env...)
	x.cmd = exec.Command(b.Path, "serve", "--host", "127.0.0.1", "--port", fmt.Sprint(port), "--base-dir", x.base, sb.Repo)
	x.cmd.Dir = sb.Repo
	x.cmd.Env = x.env
	x.cmd.Stdout, x.cmd.Stderr = &x.out, &x.out
	x.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	x.cmd.WaitDelay = 5 * time.Second
	if err := x.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.Stop)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := t3Client.Get(x.url + "/"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode/100 != 5 {
				break
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	issue := exec.CommandContext(ctx, b.Path, "auth", "session", "issue", "--token-only", "--base-dir", x.base)
	issue.Env = x.env
	issue.WaitDelay = 5 * time.Second
	tok, err := issue.Output()
	if err != nil {
		t.Fatalf("t3 auth session issue: %v\n%s", err, x.out.String())
	}
	x.token = strings.TrimSpace(string(tok))
	x.apiVersion = x.api()
	if x.apiVersion == "" {
		SkipBuild(t, "the test driver can't drive this version (it serves neither /api/orchestration/snapshot nor /api/orchestration/shell for protocol "+t3Protocol+")")
	}
	return x
}

func (x *T3) api() string {
	x.t.Helper()
	switch {
	case x.servesJSON("/api/orchestration/snapshot", nil):
		return "0.0"
	case x.servesJSON("/api/orchestration/shell", http.Header{t3ProtocolHeader: {t3Protocol}}):
		return "0.1"
	}
	return ""
}

type t3Output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *t3Output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *t3Output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

func (sb *Sandbox) t3Shell() string {
	path := filepath.Join(sb.Dir, "t3-shell")
	script := "#!/bin/sh\n# T3 runs `$SHELL -ilc CMD`: run CMD alone, with no login profile.\nfor last; do :; done\nexec /bin/sh -c \"$last\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		sb.T.Fatal(err)
	}
	return path
}

func (x *T3) servesJSON(path string, header http.Header) bool {
	x.t.Helper()
	status, kind, body := x.get(path, header)
	switch {
	case status/100 == 2 && strings.HasPrefix(kind, "application/json"):
		return true
	case status/100 == 2 && strings.HasPrefix(kind, "text/html"), status == http.StatusNotFound, status == http.StatusBadRequest:
		return false
	}
	x.t.Fatalf("t3 GET %s: %d (%s) %s\n%s", path, status, kind, body, tail(x.out.String(), 2000))
	return false
}

func (x *T3) get(path string, header http.Header) (status int, kind string, body []byte) {
	x.t.Helper()
	var last string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		req, _ := http.NewRequest(http.MethodGet, x.url+path, nil)
		req.Header.Set("Authorization", "Bearer "+x.token)
		for k, vs := range header {
			req.Header[k] = vs
		}
		resp, err := t3Client.Do(req)
		if err != nil {
			last = err.Error()
			continue
		}
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if resp.StatusCode/100 == 5 {
			last = resp.Status + " " + string(body)
			continue
		}
		return resp.StatusCode, resp.Header.Get("Content-Type"), body
	}
	x.t.Fatalf("t3 GET %s: %s\n%s", path, last, tail(x.out.String(), 2000))
	return 0, "", nil
}

var t3Client = &http.Client{Timeout: 30 * time.Second}

func (x *T3) Stop() {
	x.once.Do(func() {
		if x.cmd.Process == nil {
			return
		}
		pgid := x.cmd.Process.Pid
		_ = syscall.Kill(-pgid, syscall.SIGINT)
		done := make(chan struct{})
		go func() { _ = x.cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			<-done
		}
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	})
}

func (x *T3) request(method, path string, body any) []byte {
	x.t.Helper()
	var rd io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		rd = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, x.url+path, rd)
	req.Header.Set("Authorization", "Bearer "+x.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := t3Client.Do(req)
	if err != nil {
		x.t.Fatalf("t3 %s %s: %v\n%s", method, path, err, tail(x.out.String(), 2000))
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		x.t.Fatalf("t3 %s %s: %s\n%s", method, path, resp.Status, data)
	}
	return data
}

func (x *T3) dispatch(cmd map[string]any) {
	x.t.Helper()
	cmd["commandId"] = uuid.NewString()
	cmd["createdAt"] = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	x.request(http.MethodPost, "/api/orchestration/dispatch", cmd)
}

func (x *T3) Project(dir string) string {
	x.t.Helper()
	id := "proj-" + uuid.NewString()[:8]
	if x.apiVersion == "0.1" {
		x.request(http.MethodPost, "/api/projects/mutate", map[string]any{"type": "project.create", "commandId": uuid.NewString(),
			"projectId": id, "title": filepath.Base(dir), "workspaceRoot": dir})
		return id
	}
	x.dispatch(map[string]any{"type": "project.create", "projectId": id, "title": filepath.Base(dir), "workspaceRoot": dir})
	return id
}

var (
	T3Codex  = map[string]any{"instanceId": "codex", "model": "gpt-5.1-codex"}
	T3Claude = map[string]any{"instanceId": "claudeAgent", "model": "claude-haiku-4-5"}
)

func (x *T3) Turn(project string, agent map[string]any, prompt string) {
	x.t.Helper()
	thread := "thread-" + uuid.NewString()[:8]
	if x.apiVersion == "0.1" {
		x.turnV2(project, thread, agent, prompt)
		return
	}
	x.dispatch(map[string]any{"type": "thread.create", "threadId": thread, "projectId": project, "title": "live", "modelSelection": agent,
		"runtimeMode": "full-access", "interactionMode": "default", "branch": nil, "worktreePath": nil})
	x.dispatch(map[string]any{"type": "thread.turn.start", "threadId": thread, "modelSelection": agent, "runtimeMode": "full-access", "interactionMode": "default",
		"message": map[string]any{"messageId": uuid.NewString(), "role": "user", "text": prompt, "attachments": []any{}}})
	x.t.Logf("T3: %v thread %s started", agent["instanceId"], thread)
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		switch state := x.turnState(thread); state {
		case "completed":
			x.t.Logf("T3: %v thread %s completed", agent["instanceId"], thread)
			return
		case "failed", "interrupted", "error":
			x.t.Fatalf("T3's %v thread %s: turn %s\n%s", agent["instanceId"], thread, state, tail(x.out.String(), 3000))
		}
		time.Sleep(time.Second)
	}
	x.t.Fatalf("T3's %v thread %s never settled\n%s", agent["instanceId"], thread, tail(x.out.String(), 3000))
}

func (x *T3) turnState(thread string) string {
	var snap any
	if json.Unmarshal(x.request(http.MethodGet, "/api/orchestration/snapshot", nil), &snap) != nil {
		return ""
	}
	var state string
	var walk func(v any)
	walk = func(v any) {
		switch o := v.(type) {
		case map[string]any:
			if o["id"] == thread || o["threadId"] == thread {
				if lt, ok := o["latestTurn"].(map[string]any); ok {
					state, _ = lt["state"].(string)
				}
			}
			for _, e := range o {
				walk(e)
			}
		case []any:
			for _, e := range o {
				walk(e)
			}
		}
	}
	walk(snap)
	return state
}

const (
	t3ProtocolHeader = "x-t3-orchestration-protocol"
	t3Protocol       = "2"
)

func (x *T3) turnV2(project, thread string, agent map[string]any, prompt string) {
	x.t.Helper()
	x.rpc("orchestration.launchThread", map[string]any{"commandId": uuid.NewString(), "creationSource": "web", "threadId": thread,
		"projectId": project, "title": "live", "modelSelection": agent, "runtimeMode": "full-access", "interactionMode": "default",
		"workspaceStrategy": map[string]any{"type": "root"},
		"initialMessage":    map[string]any{"messageId": uuid.NewString(), "text": prompt, "attachments": []any{}}})
	x.t.Logf("T3: %v thread %s started", agent["instanceId"], thread)
	seen := "no such thread in T3's shell snapshot"
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		if th, ok := x.shellThread(thread); ok {
			if th.LatestRunID != nil && t3SettledRuns[th.Status] {
				if th.Status != "completed" {
					x.t.Fatalf("T3's %v thread %s: run %s: %s (%s)\n%s", agent["instanceId"], thread, th.Status, th.LastError, th.LastErrorClass, tail(x.out.String(), 3000))
				}
				x.t.Logf("T3: %v thread %s completed", agent["instanceId"], thread)
				return
			}
			seen = fmt.Sprintf("status %s, latest run %s, active run %s", th.Status, deref(th.LatestRunID), deref(th.ActiveRunID))
		}
		time.Sleep(time.Second)
	}
	x.t.Fatalf("T3's %v thread %s never settled (last seen: %s)\n%s", agent["instanceId"], thread, seen, tail(x.out.String(), 3000))
}

func deref(s *string) string {
	if s == nil {
		return "none"
	}
	return *s
}

var t3SettledRuns = map[string]bool{"completed": true, "interrupted": true, "failed": true, "cancelled": true, "rolled_back": true}

type t3ShellThread struct {
	ID             string          `json:"id"`
	Status         string          `json:"status"`
	LatestRunID    *string         `json:"latestRunId"`
	ActiveRunID    *string         `json:"activeRunId"`
	LastError      json.RawMessage `json:"lastError"`
	LastErrorClass json.RawMessage `json:"lastErrorClass"`
}

func (x *T3) shellThread(thread string) (t3ShellThread, bool) {
	x.t.Helper()
	var snap struct {
		Threads []t3ShellThread `json:"threads"`
	}
	status, _, data := x.get("/api/orchestration/shell", http.Header{t3ProtocolHeader: {t3Protocol}})
	if status/100 != 2 {
		x.t.Fatalf("t3 shell snapshot: %d %s\n%s", status, tail(string(data), 2000), tail(x.out.String(), 2000))
	}
	if err := json.Unmarshal(data, &snap); err != nil {
		x.t.Fatalf("t3 shell snapshot: %v\n%s", err, tail(string(data), 2000))
	}
	for _, th := range snap.Threads {
		if th.ID == thread {
			return th, true
		}
	}
	return t3ShellThread{}, false
}

func (x *T3) rpc(tag string, payload any) json.RawMessage {
	x.t.Helper()
	cfg, err := websocket.NewConfig(strings.Replace(x.url, "http", "ws", 1)+"/ws?orchestrationProtocol="+t3Protocol, x.url)
	if err != nil {
		x.t.Fatal(err)
	}
	cfg.Header.Set("Authorization", "Bearer "+x.token)
	ctx, cancel := context.WithTimeout(context.Background(), t3Client.Timeout)
	defer cancel()
	ws, err := cfg.DialContext(ctx)
	if err != nil {
		x.t.Fatalf("t3 %s: %v\n%s", tag, err, tail(x.out.String(), 2000))
	}
	defer func() { _ = ws.Close() }()
	_ = ws.SetDeadline(time.Now().Add(t3Client.Timeout))
	const id = "1"
	req := map[string]any{"_tag": "Request", "id": id, "tag": tag, "payload": payload, "headers": []any{}}
	if err := websocket.JSON.Send(ws, req); err != nil {
		x.t.Fatalf("t3 %s: %v\n%s", tag, err, tail(x.out.String(), 2000))
	}
	for {
		var msg struct {
			Tag       string          `json:"_tag"`
			RequestID string          `json:"requestId"`
			Defect    json.RawMessage `json:"defect"`
			Exit      struct {
				Tag   string          `json:"_tag"`
				Value json.RawMessage `json:"value"`
				Cause json.RawMessage `json:"cause"`
			} `json:"exit"`
		}
		if err := websocket.JSON.Receive(ws, &msg); err != nil {
			x.t.Fatalf("t3 %s: no answer: %v\n%s", tag, err, tail(x.out.String(), 2000))
		}
		switch {
		case msg.Tag == "Exit" && msg.RequestID == id:
			if msg.Exit.Tag != "Success" {
				x.t.Fatalf("t3 %s: %s %s\n%s", tag, msg.Exit.Tag, tail(string(msg.Exit.Cause), 2000), tail(x.out.String(), 2000))
			}
			return msg.Exit.Value
		case msg.Tag == "Defect":
			x.t.Fatalf("t3 %s: defect: %s\n%s", tag, tail(string(msg.Defect), 2000), tail(x.out.String(), 2000))
		}
	}
}

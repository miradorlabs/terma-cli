//go:build !windows

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"
)

const (
	chaosHookLimit   = 10 * time.Second
	chaosCommitLimit = 20 * time.Second
	chaosRelayRecord = "relay record"
	chaosRelaySpan   = "relay span"
	chaosLargeExport = 600 << 10
	chaosHookStart   = "terma.session.start"
	chaosHookEnd     = "terma.session.end"
	chaosHookFiles   = "terma.files.touched"
)

type chaosWorker struct {
	c    *chaosRun
	id   int
	rng  *rand.Rand
	repo string
}

func (c *chaosRun) newWorker(id int) *chaosWorker {
	repo := filepath.Join(c.sb.Dir, fmt.Sprintf("worker-%d", id))
	c.sb.git("clone", "-q", c.sb.Repo, repo)
	for _, args := range [][]string{
		{"remote", "set-url", "origin", "https://github.com/acme/repo.git"},
		{"config", "user.email", "chaos@terma.test"}, {"config", "user.name", "Terma Chaos"}, {"config", "commit.gpgsign", "false"},
	} {
		c.sb.gitIn(repo, args...)
	}
	w := &chaosWorker{c: c, id: id, rng: rand.New(rand.NewSource(c.seed*1000 + int64(id))), repo: repo}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workers = append(c.workers, w)
	return w
}

func (w *chaosWorker) label() string { return strconv.Itoa(w.id) }

func (w *chaosWorker) loop(stop <-chan struct{}) {
	for n := 0; ; n++ {
		select {
		case <-stop:
			return
		default:
		}
		w.c.world.RLock()
		w.session(fmt.Sprintf("%s-w%d-%d", w.c.user.name, w.id, n), true)
		w.c.world.RUnlock()
		w.pause(300)
	}
}

func (w *chaosWorker) pause(ms int) { time.Sleep(time.Duration(w.rng.Intn(ms)) * time.Millisecond) }

func (w *chaosWorker) session(id string, killable bool) {
	if !w.hook(id, "session-start", "SessionStart", map[string]any{"source": "startup"}, chaosHookStart, "", killable) {
		return
	}
	turns := 1 + w.rng.Intn(3)
	for turn := range turns {
		w.hook(id, "user-prompt-submit", "UserPromptSubmit", map[string]any{"prompt": "carry on"}, "", "", killable)
		w.export(id, fmt.Sprintf("%s-r%d", id, turn))
		file := fmt.Sprintf("src/%s-%d.txt", id, turn)
		path := filepath.Join(w.repo, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
			err = os.WriteFile(path, []byte(id+"\n"), 0o644)
			if err != nil {
				w.c.t.Errorf("write %s: %v", path, err)
			}
		}
		edited := w.hook(id, "post-tool-use", "PostToolUse", map[string]any{"tool_name": "Write", "tool_use_id": fmt.Sprintf("tool-%d", turn),
			"tool_input": map[string]any{"file_path": path, "content": id}, "tool_response": map[string]any{"filePath": path, "type": "create"}}, chaosHookFiles, file, killable)
		if w.rng.Intn(2) == 0 {
			w.commit(id, file, edited)
		}
		w.hook(id, "stop", "Stop", nil, "", "", killable)
		w.pause(150)
	}
	w.hook(id, "session-end", "SessionEnd", map[string]any{"reason": "exit"}, chaosHookEnd, "", killable)
}

func (w *chaosWorker) hook(id, event, name string, extra map[string]any, expect, key string, killable bool) bool {
	payload := map[string]any{"session_id": id, "cwd": w.repo, "hook_event_name": name}
	for k, v := range extra {
		payload[k] = v
	}
	in, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), chaosHookLimit)
	defer cancel()
	cmd := w.c.command(ctx, "hook", "--user", event)
	cmd.Dir, cmd.Stdin, cmd.Env = w.repo, bytes.NewReader(in), append(cmd.Env, "TERMA_DEBUG=1")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	killed := killable && w.c.killHooks.Load() && w.rng.Intn(2) == 0
	if killed {
		w.c.hooksKilled.Add(1)
		defer time.AfterFunc(time.Duration(w.rng.Intn(30))*time.Millisecond, cancel).Stop()
	}
	began := time.Now()
	err := cmd.Run()
	took := time.Since(began)
	if killed {
		return false
	}
	w.c.ledger.hookRan(took)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		w.c.violate("hooks_never_block", "%s took over %v in %s", event, chaosHookLimit, id)
		return false
	case err != nil:
		w.c.violate("hooks_never_fail", "%s in %s: %v: %s", event, id, err, tail(out.String(), 300))
		return false
	}
	if expect != "" {
		w.c.ledger.expect(chaosRecord{session: id, kind: expect, key: key}, began, strings.TrimSpace(out.String()))
	}
	return true
}

func (w *chaosWorker) commit(id, file string, edited bool) {
	ctx, cancel := context.WithTimeout(context.Background(), chaosCommitLimit)
	defer cancel()
	for _, args := range [][]string{{"add", "--", file}, {"commit", "-q", "-m", "work in " + id, "--", file}} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env, cmd.WaitDelay = w.repo, w.c.sb.termaEnv(), 2*time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			w.c.violate("commits_never_fail", "git %s in %s: %v: %s", args[0], id, err, tail(string(out), 300))
			return
		}
	}
	show := exec.CommandContext(ctx, "git", "log", "-1", "--format=%(trailers:key=Agent-Session-Id,valueonly)")
	show.Dir, show.Env = w.repo, w.c.sb.baseEnv()
	stamps, _ := show.Output()
	w.c.ledger.committed(edited, slices.Contains(strings.Fields(string(stamps)), id), fmt.Sprintf("%s at %.1fs", file, w.c.at()))
}

func (w *chaosWorker) export(session, request string) {
	attr := func(k, v string) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
	}
	began := time.Now()
	text := "claude_code.api_request"
	if w.rng.Intn(8) == 0 {
		text += strings.Repeat(" padding", chaosLargeExport/8)
	}
	body, err := proto.Marshal(&collogspb.ExportLogsServiceRequest{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{attr("service.name", "claude-code")}},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: "com.anthropic.claude_code.events"}, LogRecords: []*logspb.LogRecord{{
			TimeUnixNano: uint64(began.UnixNano()), Body: attr("", text).Value,
			Attributes: []*commonpb.KeyValue{attr("event.name", "api_request"), attr("session.id", session), attr("request_id", request), attr("model", "claude-haiku-4-5")},
		}}}},
	}}})
	if err != nil {
		w.c.t.Errorf("encode an export: %v", err)
		return
	}
	w.post("logs", body, chaosRecord{session: session, kind: chaosRelayRecord, key: request}, began)
	if w.rng.Intn(3) != 0 {
		return
	}
	trace := make([]byte, 24)
	w.rng.Read(trace)
	body, err = proto.Marshal(&coltracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{attr("service.name", "claude-code")}},
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: "com.anthropic.claude_code.tracing"}, Spans: []*tracepb.Span{{
			TraceId: trace[:16], SpanId: trace[16:], Name: "claude_code.llm_request", StartTimeUnixNano: uint64(began.UnixNano()), EndTimeUnixNano: uint64(began.UnixNano() + 1),
			Attributes: []*commonpb.KeyValue{attr("session.id", session), attr("request_id", request)},
		}}}},
	}}})
	if err != nil {
		w.c.t.Errorf("encode a trace: %v", err)
		return
	}
	w.post("traces", body, chaosRecord{session: session, kind: chaosRelaySpan, key: request}, began)
}

func (w *chaosWorker) post(signal string, body []byte, record chaosRecord, began time.Time) {
	for attempt := range 4 {
		time.Sleep(time.Duration(attempt) * 400 * time.Millisecond)
		req, _ := http.NewRequest(http.MethodPost, "http://"+w.c.sb.relayAddr+"/v1/"+signal, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/x-protobuf")
		req.Header.Set("Authorization", "Bearer "+w.c.sb.relayToken())
		resp, err := chaosAgentHTTP.Do(req)
		if err != nil {
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			w.c.ledger.expect(record, began, "")
			return
		}
	}
	w.c.ledger.exportGaveUp()
}

var chaosAgentHTTP = &http.Client{Timeout: 10 * time.Second}

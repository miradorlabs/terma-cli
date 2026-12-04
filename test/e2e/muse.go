package e2e

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const museModel = "muse-spark-1.3"

func forEachMuse(t *testing.T, run func(t *testing.T, b Binary)) {
	t.Helper()
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	skipUnlessSelected(t, "muse")
	builds := resolve(t, "muse", cmp.Or(os.Getenv("TERMA_E2E_MUSE_VERSIONS"), "installed"), func() ([]string, error) {
		return nil, errors.New("muse builds are not listed publicly")
	}, func(string) (string, error) { return "", errors.New("muse builds are not downloaded") })
	if len(builds) == 0 {
		Record(t.Name(), "not run", "muse is not installed")
		t.Skip("muse is not installed")
	}
	for _, b := range builds {
		t.Run(b.Label(), func(t *testing.T) { scenarioOfBuild(t, b); run(t, b) })
	}
}

func (sb *Sandbox) museData() string { return filepath.Join(sb.Dir, "muse-data") }

func (sb *Sandbox) UseMuse(b Binary) {
	t := sb.T
	t.Helper()
	if err := os.Symlink(b.Path, filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "muse")); err != nil {
		t.Fatal(err)
	}
	sb.ExtraEnv = append(sb.ExtraEnv, "META_API_KEY=synthetic", "MUSE_NO_AUTO_UPDATE=1", "XDG_DATA_HOME="+sb.museData())
}

func (sb *Sandbox) MuseRun(baseURL, dir, prompt string) string {
	t := sb.T
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "muse"),
		"exec", "--model", museModel, "--base-url", baseURL, "--yolo", "--disable-reminders", prompt)
	cmd.Dir = dir
	cmd.Env = sb.termaEnv()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("muse exec: %v\n%s", err, tail(out.String(), 3000))
	}
	return out.String()
}

type museCall struct {
	Tool string
	Args map[string]any
}

var museNoReminder = map[string]any{"decision": "none", "reason": "nothing to remind", "advisory_text": nil, "confidence": nil,
	"priority": nil, "skill_id": nil, "visible_for_steps": nil}

func museProvider(calls *atomic.Int32, steps []museCall) http.Handler {
	var mu sync.Mutex
	threads := map[string]int{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[]}`)
			return
		case r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/responses"):
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		n := calls.Add(1)
		mu.Lock()
		threads[r.Header.Get("X-Tbh-Thread-Id")]++
		step := threads[r.Header.Get("X-Tbh-Thread-Id")]
		mu.Unlock()
		var call *museCall
		switch role := r.Header.Get("X-Tbh-Agent-Role"); {
		case strings.HasPrefix(role, "reminder:") && step == 1:
			call = &museCall{"muse.submit_reminder_decision", museNoReminder}
		case role == "main" && step <= len(steps):
			call = &steps[step-1]
		}
		writeMuseResponse(w, n, call)
	})
}

func writeMuseResponse(w http.ResponseWriter, n int32, call *museCall) {
	w.Header().Set("Content-Type", "text/event-stream")
	seq := 0
	emit := func(name string, payload map[string]any) {
		payload["type"], payload["sequence_number"] = name, seq
		seq++
		data, _ := json.Marshal(payload)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
	}
	response := func(status string, output []any) map[string]any {
		return map[string]any{"id": fmt.Sprintf("resp_muse_%d", n), "object": "response", "created_at": 1, "model": museModel, "status": status, "output": output}
	}
	emit("response.created", map[string]any{"response": response("in_progress", []any{})})
	var item map[string]any
	if call != nil {
		id := fmt.Sprintf("fc_muse_%d", n)
		args, _ := json.Marshal(call.Args)
		item = map[string]any{"type": "function_call", "id": id, "call_id": fmt.Sprintf("call_muse_%d", n), "name": call.Tool, "arguments": string(args), "status": "completed"}
		emit("response.output_item.added", map[string]any{"output_index": 0, "item": mergedMap(item, map[string]any{"arguments": "", "status": "in_progress"})})
		emit("response.function_call_arguments.delta", map[string]any{"item_id": id, "output_index": 0, "delta": string(args)})
		emit("response.function_call_arguments.done", map[string]any{"item_id": id, "output_index": 0, "arguments": string(args)})
	} else {
		id := fmt.Sprintf("msg_muse_%d", n)
		part := map[string]any{"type": "output_text", "text": "TERMA_TELEMETRY_REPLY", "annotations": []any{}}
		item = map[string]any{"type": "message", "id": id, "role": "assistant", "status": "completed", "content": []any{part}}
		at := map[string]any{"item_id": id, "output_index": 0, "content_index": 0}
		emit("response.output_item.added", map[string]any{"output_index": 0, "item": mergedMap(item, map[string]any{"status": "in_progress", "content": []any{}})})
		emit("response.content_part.added", mergedMap(at, map[string]any{"part": mergedMap(part, map[string]any{"text": ""})}))
		emit("response.output_text.delta", mergedMap(at, map[string]any{"delta": "TERMA_TELEMETRY_REPLY"}))
		emit("response.output_text.done", mergedMap(at, map[string]any{"text": "TERMA_TELEMETRY_REPLY"}))
		emit("response.content_part.done", mergedMap(at, map[string]any{"part": part}))
	}
	emit("response.output_item.done", map[string]any{"output_index": 0, "item": item})
	done := response("completed", []any{item})
	done["usage"] = map[string]any{"total_tokens": 16, "input_tokens": 12, "output_tokens": 4,
		"input_tokens_details": map[string]any{"cached_tokens": 3}, "output_tokens_details": map[string]any{"reasoning_tokens": 1}}
	emit("response.completed", map[string]any{"response": done})
}

func mergedMap(a, b map[string]any) map[string]any {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}

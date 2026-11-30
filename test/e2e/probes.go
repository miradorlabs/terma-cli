package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const probeTimeout = 60 * time.Second

func probesSelected(spec string, names ...string) bool {
	spec = strings.TrimSpace(spec)
	switch spec {
	case "", "all":
		return true
	case "none":
		return false
	}
	for part := range strings.SplitSeq(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		for _, name := range names {
			if name == part || strings.HasPrefix(name, part+"-") {
				return true
			}
		}
	}
	return false
}

func probeOn(names ...string) bool {
	return probesSelected(os.Getenv("TERMA_E2E_PROBES"), names...)
}

func skipUnlessProbe(t *testing.T, names ...string) {
	t.Helper()
	if !probeOn(names...) {
		t.Skipf("TERMA_E2E_PROBES does not select %s", strings.Join(names, ", "))
	}
}

type probeSwitch struct {
	t        *testing.T
	b        Binary
	next     http.Handler
	mu       sync.Mutex
	current  string
	handlers map[string]http.Handler
}

func captureSwitch(t *testing.T, b Binary, probe string, next http.Handler) *probeSwitch {
	t.Helper()
	s := &probeSwitch{t: t, b: b, next: next, handlers: map[string]http.Handler{}}
	s.Set(probe)
	return s
}

func (s *probeSwitch) Set(probe string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handlers[probe] == nil {
		s.handlers[probe] = CaptureProbe(s.t, s.b, probe, s.next)
	}
	s.current = probe
}

func (s *probeSwitch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	h := s.handlers[s.current]
	s.mu.Unlock()
	h.ServeHTTP(w, r)
}

func failingFirst(n, status, retryAfter int, body string, match func(*http.Request) bool, next http.Handler) http.Handler {
	var failed atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if match(r) && int(failed.Add(1)) <= n {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type retryProbe struct {
	Status            int    `json:"status"`
	FailedFirst       int    `json:"failed_first"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
	Succeeded         bool   `json:"succeeded"`
	Error             string `json:"error,omitempty"`
}

type toolOutputProbe struct {
	Command string `json:"command"`
	Bytes   int    `json:"bytes"`
	Lines   int    `json:"lines"`
	Line    string `json:"line"`
}

const (
	toolOutputLines = 25000
	toolOutputLine  = "TERMA-LINE-%06d"
)

func largeOutput() toolOutputProbe {
	return toolOutputProbe{Command: fmt.Sprintf("seq -f 'TERMA-LINE-%%06g' 1 %d", toolOutputLines),
		Bytes: toolOutputLines * (len(fmt.Sprintf(toolOutputLine, 1)) + 1), Lines: toolOutputLines, Line: toolOutputLine}
}

func claudeUsage(input, output, cacheRead, write5m, write1h int) map[string]any {
	return map[string]any{"input_tokens": input, "output_tokens": output, "cache_read_input_tokens": cacheRead,
		"cache_creation_input_tokens": write5m + write1h,
		"cache_creation":              map[string]any{"ephemeral_5m_input_tokens": write5m, "ephemeral_1h_input_tokens": write1h}}
}

func codexUsage(input, cached, output int) map[string]any {
	return map[string]any{"input_tokens": input, "output_tokens": output, "total_tokens": input + output,
		"input_tokens_details": map[string]any{"cached_tokens": cached}, "output_tokens_details": map[string]any{"reasoning_tokens": 0}}
}

type usageWriter struct {
	http.ResponseWriter
	usage map[string]any
}

func (w *usageWriter) Write(p []byte) (int, error) {
	text := string(p)
	if !strings.Contains(text, "response.completed") {
		return w.ResponseWriter.Write(p)
	}
	var out strings.Builder
	for line := range strings.Lines(text) {
		data, ok := strings.CutPrefix(line, "data: ")
		var ev map[string]any
		if ok && json.Unmarshal([]byte(data), &ev) == nil && ev["type"] == "response.completed" {
			if resp, _ := ev["response"].(map[string]any); resp != nil {
				resp["usage"] = w.usage
			}
			enc, _ := json.Marshal(ev)
			line = "data: " + string(enc) + "\n"
		}
		out.WriteString(line)
	}
	if _, err := w.ResponseWriter.Write([]byte(out.String())); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *usageWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

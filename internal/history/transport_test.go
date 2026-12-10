package history

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type fakeSignIn struct {
	mu      sync.Mutex
	account string
	tokens  []string
	idx     int
	refused []string
	retired []string
}

func (f *fakeSignIn) Account() string { return f.account }
func (f *fakeSignIn) Token(_ context.Context, account string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if account != f.account || len(f.tokens) == 0 {
		return "", nil
	}
	tok := f.tokens[min(f.idx, len(f.tokens)-1)]
	return tok, nil
}
func (f *fakeSignIn) Refused(_ context.Context, tok string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused = append(f.refused, tok)
	if f.idx+1 < len(f.tokens) {
		f.idx++
	}
}
func (f *fakeSignIn) Retired(tok string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retired = append(f.retired, tok)
}

func encodePartialSuccess(rejected int64, msg string) []byte {
	var ps []byte
	if rejected > 0 {
		ps = protowire.AppendTag(ps, 1, protowire.VarintType)
		ps = protowire.AppendVarint(ps, uint64(rejected))
	}
	if msg != "" {
		ps = protowire.AppendTag(ps, 2, protowire.BytesType)
		ps = protowire.AppendString(ps, msg)
	}
	var resp []byte
	resp = protowire.AppendTag(resp, 1, protowire.BytesType)
	resp = protowire.AppendBytes(resp, ps)
	return resp
}

func TestChunkLogsSplitsAtCapAndCutsOversizedSingleRecord(t *testing.T) {
	t.Parallel()
	makeRec := func(size int) *logspb.LogRecord {
		return &logspb.LogRecord{
			Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.Repeat("x", size)}},
		}
	}
	batch := &logspb.LogsData{
		ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "test"}}},
			}},
			ScopeLogs: []*logspb.ScopeLogs{{
				Scope:      &commonpb.InstrumentationScope{Name: "scope"},
				LogRecords: []*logspb.LogRecord{makeRec(600), makeRec(600), makeRec(600), makeRec(600)},
			}},
		}},
	}
	chunks, err := chunkLogs([]*logspb.LogsData{batch}, 1400)
	if err != nil {
		t.Fatal(err)
	}
	if len(chunks) != 2 {
		t.Fatalf("got %d chunks, want 2", len(chunks))
	}
	for i, ch := range chunks {
		if len(ch.Body) > 1400 {
			t.Errorf("chunk %d size %d > 1400", i, len(ch.Body))
		}
	}

	oversized := &logspb.LogsData{
		ResourceLogs: []*logspb.ResourceLogs{{
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{makeRec(2000)}}},
		}},
	}
	cut, err := chunkLogs([]*logspb.LogsData{oversized}, 1400)
	if err != nil {
		t.Fatalf("oversized record error = %v, want it cut to fit", err)
	}
	if len(cut) != 1 || cut[0].Records != 1 || len(cut[0].Body) > 1400 {
		t.Fatalf("got %d chunks, want the cut record alone within 1400 bytes", len(cut))
	}
}

func TestTransportPacingAt8MiBPerSecAndSerialFlight(t *testing.T) {
	t.Parallel()
	var inFlight, maxInFlight atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		if r.Header.Get(sendas.ProjectHeader) != "project-1" {
			t.Errorf("missing %s header", sendas.ProjectHeader)
		}
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	clock := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	var sleeps []time.Duration
	tr := &Transport{
		Version:     "test",
		HTTP:        srv.Client(),
		SignIn:      &fakeSignIn{account: "acc1", tokens: []string{"tok-1"}},
		BytesPerSec: TargetBytesPerSec,
		Now:         func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			clock = clock.Add(d)
			return nil
		},
	}
	pacer := tr.NewRoutePacer()
	payload := make([]byte, 1<<20)
	for range 3 {
		if err := pacer.Send(context.Background(), SendRequest{
			Endpoint: srv.URL, ProjectID: "project-1", Account: "acc1", Body: payload,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if maxInFlight.Load() != 1 {
		t.Fatalf("max in-flight = %d, want 1", maxInFlight.Load())
	}
	if len(sleeps) != 2 || sleeps[0] != 125*time.Millisecond || sleeps[1] != 125*time.Millisecond {
		t.Fatalf("pacing sleeps = %v, want [125ms 125ms]", sleeps)
	}
}

func TestTransportBackoffOn429RetryAfterAnd5xx(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch attempts.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	clock := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	var sleeps []time.Duration
	tr := &Transport{
		Version:        "test",
		HTTP:           srv.Client(),
		SignIn:         &fakeSignIn{account: "acc1", tokens: []string{"tok-1"}},
		InitialBackoff: time.Second,
		MaxBackoff:     30 * time.Second,
		Rand:           func() float64 { return 0 },
		Now:            func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			clock = clock.Add(d)
			return nil
		},
	}
	pacer := tr.NewRoutePacer()
	if err := pacer.Send(context.Background(), SendRequest{
		Endpoint: srv.URL, ProjectID: "project-1", Account: "acc1", Body: []byte("abc"),
	}); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", attempts.Load())
	}
	if len(sleeps) < 2 || sleeps[0] != 7*time.Second || sleeps[1] != 10*time.Second {
		t.Fatalf("backoff sleeps = %v, want [7s, 10s]: Retry-After as sent, then the 503 throttle fallback", sleeps)
	}
}

func TestTransportPartialSuccessAndAuthResponses(t *testing.T) {
	t.Parallel()
	t.Run("partial_success_returns_permanent_error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(encodePartialSuccess(3, "record too large"))
		}))
		defer srv.Close()
		tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}}}
		err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
		var perm *PermanentError
		if !errors.As(err, &perm) || perm.Rejected != 3 || !strings.Contains(perm.Reason, "record too large") {
			t.Fatalf("err = %v, want PermanentError(rejected=3, record too large)", err)
		}
	})

	t.Run("401_refreshes_once_and_retries", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Header.Get("Authorization") != "Bearer tok-fresh" {
				t.Errorf("second call auth = %q, want tok-fresh", r.Header.Get("Authorization"))
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		si := &fakeSignIn{account: "a", tokens: []string{"tok-old", "tok-fresh"}}
		tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: si}
		if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
			t.Fatal(err)
		}
		if len(si.refused) != 1 || si.refused[0] != "tok-old" {
			t.Fatalf("refused = %v, want [tok-old]", si.refused)
		}
	})

	t.Run("403_ORG_NOT_ACCESSIBLE_does_not_retire_token", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ORG_NOT_ACCESSIBLE"}]}`))
		}))
		defer srv.Close()
		si := &fakeSignIn{account: "a", tokens: []string{"tok-1"}}
		tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: si}
		err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
		if _, ok := errors.AsType[*OrgAccessLostError](err); !ok {
			t.Fatalf("err = %v, want *OrgAccessLostError", err)
		}
		if len(si.retired) != 0 || len(si.refused) != 0 {
			t.Fatalf("ORG_NOT_ACCESSIBLE must not retire or refuse shared user token: retired=%v refused=%v", si.retired, si.refused)
		}
	})

	t.Run("SIGN_IN_RETIRED_marks_retired", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`))
		}))
		defer srv.Close()
		si := &fakeSignIn{account: "a", tokens: []string{"tok-1"}}
		tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: si}
		err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
		if _, ok := errors.AsType[*SignInRetiredError](err); !ok {
			t.Fatalf("err = %v, want *SignInRetiredError", err)
		}
		if len(si.retired) != 1 || si.retired[0] != "tok-1" {
			t.Fatalf("retired = %v, want [tok-1]", si.retired)
		}
		if len(si.refused) != 0 {
			t.Fatalf("SIGN_IN_RETIRED must not refresh: refused = %v", si.refused)
		}
	})

	t.Run("second_401_403_404_405_return_route_error_not_permanent", func(t *testing.T) {
		for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(code)
				_, _ = w.Write([]byte("denied"))
			}))
			si := &fakeSignIn{account: "a", tokens: []string{"tok-1", "tok-2"}}
			tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: si}
			err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
			srv.Close()
			if _, ok := errors.AsType[*RouteError](err); !ok {
				t.Fatalf("HTTP %d error = %T (%v), want *RouteError", code, err, err)
			}
			if _, ok := errors.AsType[*PermanentError](err); ok {
				t.Fatalf("HTTP %d must not return *PermanentError", code)
			}
		}
	})

	t.Run("200_html_or_truncated_body_never_succeeds", func(t *testing.T) {
		htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>Sign in</body></html>"))
		}))
		defer htmlSrv.Close()
		tr := &Transport{
			Version: "test", HTTP: htmlSrv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}},
			MaxRetries: 1, InitialBackoff: time.Millisecond, Sleep: func(context.Context, time.Duration) error { return nil },
		}
		err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: htmlSrv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
		if _, ok := errors.AsType[*TransientError](err); !ok {
			t.Fatalf("HTML 200 error = %T (%v), want *TransientError", err, err)
		}

		truncSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte{0x0a, 0x04})
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close()
				}
			}
		}))
		defer truncSrv.Close()
		tr2 := &Transport{
			Version: "test", HTTP: truncSrv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}},
			MaxRetries: 1, InitialBackoff: time.Millisecond, Sleep: func(context.Context, time.Duration) error { return nil },
		}
		err = tr2.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: truncSrv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
		if _, ok := errors.AsType[*TransientError](err); !ok {
			t.Fatalf("truncated 200 error = %T (%v), want *TransientError", err, err)
		}
	})
}

func chunkLogs(batches []*logspb.LogsData, maxBytes int) ([]Chunk, error) {
	var chunks []Chunk
	w := NewChunkWriter(maxBytes, func(ch Chunk) error {
		chunks = append(chunks, ch)
		return nil
	})
	for _, batch := range batches {
		if err := w.Add(batch); err != nil {
			return nil, err
		}
	}
	if err := w.Flush(); err != nil {
		return nil, err
	}
	return chunks, nil
}

type pathRecorder struct {
	mu    sync.Mutex
	paths []string
	uas   []string
}

func (p *pathRecorder) add(r *http.Request) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paths = append(p.paths, r.URL.Path)
	p.uas = append(p.uas, r.Header.Get("User-Agent"))
	return len(p.paths)
}

func (p *pathRecorder) list() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.paths...)
}

func fakeClockTransport(srv *httptest.Server, si *fakeSignIn) (*Transport, *[]time.Duration) {
	clock := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var sleeps []time.Duration
	return &Transport{
		Version: "test",
		HTTP:    srv.Client(),
		SignIn:  si,
		Rand:    func() float64 { return 0 },
		Now:     func() time.Time { return clock },
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			clock = clock.Add(d)
			return nil
		},
	}, &sleeps
}

func TestTransportSendsToHistoricalPathsWithHistoryUserAgent(t *testing.T) {
	t.Parallel()
	rec := &pathRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr, sleeps := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
	pacer := tr.NewRoutePacer()
	for _, path := range []string{otlpLogsPath, otlpTracesPath, ""} {
		if err := pacer.Send(context.Background(), SendRequest{Endpoint: srv.URL, Path: path, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"/v1/historical/logs", "/v1/historical/traces", "/v1/historical/logs"}
	if got := rec.list(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	for _, ua := range rec.uas {
		if ua != "terma-history/test" {
			t.Fatalf("User-Agent = %q, want terma-history/test", ua)
		}
	}
	_ = sleeps
}

func TestTransportFallsBackToLegacyPathsOnceWithoutPacingDelay(t *testing.T) {
	t.Parallel()
	rec := &pathRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		if strings.HasPrefix(r.URL.Path, "/v1/historical/") {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	tr, sleeps := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
	tr.BytesPerSec = TargetBytesPerSec
	pacer := tr.NewRoutePacer()
	payload := make([]byte, 1<<20)
	for _, path := range []string{otlpLogsPath, otlpTracesPath} {
		if err := pacer.Send(context.Background(), SendRequest{Endpoint: srv.URL, Path: path, ProjectID: "p1", Account: "a", Body: payload}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, Path: otlpLogsPath, ProjectID: "p2", Account: "a", Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	want := []string{"/v1/historical/logs", "/v1/logs", "/v1/historical/traces", "/v1/traces", "/v1/logs"}
	if got := rec.list(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v: one 404 per signal on the historical path, then that signal's legacy path for the rest of the upload", got, want)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 125*time.Millisecond {
		t.Fatalf("sleeps = %v, want [125ms]: the 404 must not add a pacing delay", *sleeps)
	}
}

func TestTransportLegacyPath404AfterFallbackIsARouteError(t *testing.T) {
	t.Parallel()
	rec := &pathRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	tr, _ := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
	err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, Path: otlpLogsPath, ProjectID: "p1", Account: "a", Body: []byte("x")})
	if routeErr, ok := errors.AsType[*RouteError](err); !ok || routeErr.Status != http.StatusNotFound {
		t.Fatalf("err = %T %v, want *RouteError 404", err, err)
	}
	if got := rec.list(); len(got) != 2 {
		t.Fatalf("paths = %v, want historical then legacy", got)
	}
}

func TestTransportPartialSuccessOnHistoricalPath(t *testing.T) {
	t.Parallel()
	rec := &pathRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.add(r)
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(encodePartialSuccess(2, "too old"))
	}))
	defer srv.Close()
	tr, _ := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
	err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, Path: otlpLogsPath, ProjectID: "p1", Account: "a", Body: []byte("x")})
	if perm, ok := errors.AsType[*PermanentError](err); !ok || perm.Rejected != 2 || !strings.Contains(perm.Reason, "too old") {
		t.Fatalf("err = %v, want PermanentError(rejected=2, too old)", err)
	}
	if got := rec.list(); len(got) != 1 || got[0] != "/v1/historical/logs" {
		t.Fatalf("paths = %v", got)
	}
}

func TestTransportThrottleHasItsOwnBudget(t *testing.T) {
	t.Parallel()
	t.Run("15_429s_then_success", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) <= 15 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		tr, sleeps := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
		tr.Rand = func() float64 { return 1 }
		if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
			t.Fatalf("15 throttles then success: %v", err)
		}
		if calls.Load() != 16 || len(*sleeps) != 15 {
			t.Fatalf("calls = %d sleeps = %v, want 16 calls and 15 waits", calls.Load(), *sleeps)
		}
		for _, d := range *sleeps {
			if d != 2500*time.Millisecond {
				t.Fatalf("wait = %v, want 2.5s (Retry-After 2s plus at most 25%%)", d)
			}
		}
	})

	t.Run("retry_after_past_budget_fails_retryable_without_waiting", func(t *testing.T) {
		for _, retryAfter := range []string{"3600", "9300000000"} {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", retryAfter)
				w.WriteHeader(http.StatusTooManyRequests)
			}))
			tr, sleeps := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
			err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
			srv.Close()
			if _, ok := errors.AsType[*TransientError](err); !ok {
				t.Fatalf("Retry-After %s: err = %T %v, want *TransientError", retryAfter, err, err)
			}
			if calls.Load() != 1 || len(*sleeps) != 0 {
				t.Fatalf("Retry-After %s: calls = %d sleeps = %v, want 1 call and no wait", retryAfter, calls.Load(), *sleeps)
			}
		}
	})

	t.Run("throttles_add_up_to_the_30m_budget", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()
		tr, sleeps := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
		err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
		if _, ok := errors.AsType[*TransientError](err); !ok {
			t.Fatalf("err = %T %v, want *TransientError", err, err)
		}
		if calls.Load() != 4 || len(*sleeps) != 3 {
			t.Fatalf("calls = %d sleeps = %v, want 4 calls and three 10m waits", calls.Load(), *sleeps)
		}
	})

	t.Run("network_budget_stays_five_retries", func(t *testing.T) {
		for _, code := range []int{http.StatusBadGateway, http.StatusGatewayTimeout, 522, http.StatusRequestTimeout} {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(code)
			}))
			tr, _ := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
			err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
			srv.Close()
			if _, ok := errors.AsType[*TransientError](err); !ok || calls.Load() != 6 {
				t.Fatalf("HTTP %d: err = %T %v calls = %d, want *TransientError after 6 calls", code, err, err, calls.Load())
			}
		}
	})

	t.Run("400_and_413_fail_the_chunk", func(t *testing.T) {
		for _, code := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(code)
			}))
			tr, _ := fakeClockTransport(srv, &fakeSignIn{account: "a", tokens: []string{"t"}})
			err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
			srv.Close()
			if perm, ok := errors.AsType[*PermanentError](err); !ok || perm.Status != code {
				t.Fatalf("HTTP %d: err = %T %v, want *PermanentError", code, err, err)
			}
		}
	})
}

func TestTransportBoundsConsecutive401Refreshes(t *testing.T) {
	t.Parallel()
	t.Run("401_refresh_429_401_refresh_200", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch calls.Add(1) {
			case 1, 3:
				w.WriteHeader(http.StatusUnauthorized)
			case 2:
				w.Header().Set("Retry-After", "1200")
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer srv.Close()
		si := &fakeSignIn{account: "a", tokens: []string{"t1", "t2", "t3"}}
		tr, _ := fakeClockTransport(srv, si)
		if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
			t.Fatal(err)
		}
		if strings.Join(si.refused, ",") != "t1,t2" || calls.Load() != 4 {
			t.Fatalf("refused = %v calls = %d, want [t1 t2] and 4 calls", si.refused, calls.Load())
		}
	})

	t.Run("persistent_401_with_fresh_bearers_stops_after_one_refresh", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		si := &fakeSignIn{account: "a", tokens: []string{"t1", "t2", "t3", "t4", "t5"}}
		tr, _ := fakeClockTransport(srv, si)
		err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
		if routeErr, ok := errors.AsType[*RouteError](err); !ok || routeErr.Status != http.StatusUnauthorized {
			t.Fatalf("err = %T %v, want *RouteError 401", err, err)
		}
		if len(si.refused) != 1 || calls.Load() != 2 {
			t.Fatalf("refused = %v calls = %d, want one refresh and 2 calls", si.refused, calls.Load())
		}
	})

	t.Run("server_key_401_never_refreshes", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		si := &fakeSignIn{account: "a", tokens: []string{"t1", "t2"}}
		tr, _ := fakeClockTransport(srv, si)
		err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", ServerKey: "sk", Body: []byte("x")})
		if _, ok := errors.AsType[*RouteError](err); !ok || len(si.refused) != 0 {
			t.Fatalf("err = %T %v refused = %v, want *RouteError and no refresh", err, err, si.refused)
		}
	})
}

type slowRefuseSignIn struct {
	*fakeSignIn
	delay time.Duration
}

func (s *slowRefuseSignIn) Refused(ctx context.Context, tok string) {
	time.Sleep(s.delay)
	s.fakeSignIn.Refused(ctx, tok)
}

func TestTransportKeepaliveDuringSlowRefresh(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	var mu sync.Mutex
	var events []RetryWaitEvent
	si := &slowRefuseSignIn{fakeSignIn: &fakeSignIn{account: "a", tokens: []string{"t1", "t2"}}, delay: 80 * time.Millisecond}
	tr := &Transport{Version: "test", HTTP: srv.Client(), SignIn: si}
	tr.Keepalive = newKeepalive(func(ev RetryWaitEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, ev)
	}, 10*time.Millisecond, time.Now, realAfter)
	if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	signIn := 0
	for _, ev := range events {
		if ev.Phase == RetryPhaseSignIn && ev.Status == 0 {
			signIn++
		}
	}
	if signIn == 0 {
		t.Fatalf("events = %+v, want keepalives during the 80ms refresh", events)
	}
}

func TestTransportKeepaliveDuringThrottleWait(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "45")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	clock := newFakeKeepaliveClock()
	k, log := newFakeKeepalive(clock)
	tr := &Transport{
		Version: "test", HTTP: srv.Client(), SignIn: &fakeSignIn{account: "a", tokens: []string{"t"}},
		Rand: func() float64 { return 0 }, Now: clock.Now, Sleep: clock.Sleep, Keepalive: k,
	}
	start := clock.Now()
	if err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if waited := clock.Now().Sub(start); waited < 45*time.Second || waited > 45*time.Second+time.Millisecond {
		t.Fatalf("waited %v, want 45s", waited)
	}
	if len(log.events) != 1 {
		t.Fatalf("keepalives = %+v, want one 30s into the 45s wait", log.events)
	}
	if ev := log.events[0]; ev.Phase != RetryPhaseUpload || ev.Status != http.StatusTooManyRequests || ev.Wait != 45*time.Second || ev.Elapsed != 30*time.Second {
		t.Fatalf("keepalive = %+v, want upload 429 wait 45s elapsed 30s", ev)
	}
}

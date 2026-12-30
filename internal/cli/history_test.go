package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func readOTLPBody(t *testing.T, r *http.Request) []byte {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read OTLP body: %v", err)
		return nil
	}
	if r.Header.Get("Content-Encoding") != "gzip" {
		return body
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Errorf("gzip OTLP body: %v", err)
		return nil
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Errorf("gunzip OTLP body: %v", err)
	}
	return plain
}

func TestParseHistorySince(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

	got, err := parseHistorySince("90d", now)
	if err != nil || !got.Equal(now.Add(-90*24*time.Hour)) {
		t.Errorf("90d = (%v, %v)", got, err)
	}
	got, err = parseHistorySince("36500d", now)
	if err != nil || !got.Equal(now.Add(-time.Duration(36500)*24*time.Hour)) {
		t.Errorf("36500d = (%v, %v)", got, err)
	}
	for _, spec := range []string{"all", "ALL", " All "} {
		if got, err := parseHistorySince(spec, now); err != nil || !got.IsZero() {
			t.Errorf("%q = (%v, %v), want every session", spec, got, err)
		}
	}
	got, err = parseHistorySince("48h", now)
	if err != nil || !got.Equal(now.Add(-48*time.Hour)) {
		t.Errorf("48h = (%v, %v)", got, err)
	}
	got, err = parseHistorySince("2026-08-01", now)
	if err != nil || !got.Equal(time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("2026-08-01 = (%v, %v)", got, err)
	}
	wantErrs := map[string]string{
		"":         "--since cannot be empty",
		"0d":       `invalid --since "0d": expected a positive number of days (e.g. 90d)`,
		"-1d":      `invalid --since "-1d": expected a positive number of days (e.g. 90d)`,
		"-5d":      `invalid --since "-5d": expected a positive number of days (e.g. 90d)`,
		"abcd":     `invalid --since "abcd": expected a positive number of days (e.g. 90d)`,
		"0":        `invalid --since "0": duration must be positive`,
		"-1h":      `invalid --since "-1h": duration must be positive`,
		"nonsense": `invalid --since "nonsense": use all, a duration like 90d or 48h, or a date like 2026-08-01`,
		"36501d":   `invalid --since "36501d": exceeds maximum of 36500d; use all for every session`,
	}
	for _, spec := range []string{"200000d", "9999999999d", "900000h"} {
		if _, err := parseHistorySince(spec, now); err == nil {
			t.Errorf("parseHistorySince(%q) accepted a window past the maximum", spec)
		}
	}
	for spec, want := range wantErrs {
		if _, err := parseHistorySince(spec, now); err == nil || err.Error() != want {
			t.Errorf("parseHistorySince(%q) err = %v, want %q", spec, err, want)
		}
	}
}

type historyFixture struct {
	cfgDir         string
	stateDir       string
	claudeDir      string
	codexDir       string
	repoA          string
	repoB          string
	srv            *httptest.Server
	ccPath         string
	cxPath         string
	account        string
	mu             sync.Mutex
	holdings       int
	received       map[string][]*logspb.LogsData
	traces         map[string]int
	traceBodies    [][]byte
	held           map[string][]map[string]any
	holdingsStatus map[string]int
	holdingsBody   map[string]string
	logsStatus     map[string]int
	logsBody       map[string]string
	refreshStatus  int
	refreshBody    string
	onRefresh      func(ctx context.Context)
	onHoldings     func(proj string)
	onLogs         func(proj string)
	onLogsCtx      func(ctx context.Context, proj string)
	legacyOnly     bool
	otlpPaths      []string
	holdingsUA     []string
	throttleHeld   int
	throttleOTLP   int
	otlpEncodings  []string
	holdingsViews  []string
	holdingsVerbs  []string
	batchMissing   bool
}

func (f *historyFixture) answer(set func(f *historyFixture)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	set(f)
}

func (f *historyFixture) holdingsCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.holdings
}

func (f *historyFixture) receivedBy(project string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.received[project])
}

func newHistoryFixture(t *testing.T) *historyFixture {
	t.Helper()
	cfgDir := t.TempDir()
	stateDir := t.TempDir()
	useDirs(t, cfgDir, stateDir)
	claudeDir := t.TempDir()
	codexDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("GROK_HOME", t.TempDir())
	t.Setenv("COPILOT_HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("PI_CONFIG_DIR", "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("OPENCODE_DB", "")
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_ENV", "")
	t.Setenv("TERMA_PROFILE", "")

	repoA := t.TempDir()
	repoB := t.TempDir()
	for _, pair := range [][2]string{
		{repoA, "https://github.com/acme/repo-a.git"},
		{repoB, "https://github.com/beta/repo-b.git"},
	} {
		for _, args := range [][]string{{"init", "-q", pair[0]}, {"-C", pair[0], "remote", "add", "origin", pair[1]}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}

	fx := &historyFixture{
		cfgDir:    cfgDir,
		stateDir:  stateDir,
		claudeDir: claudeDir,
		codexDir:  codexDir,
		repoA:     repoA,
		repoB:     repoB,
		received:  map[string][]*logspb.LogsData{},
		traces:    map[string]int{},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, historical := r.URL.Path, strings.HasPrefix(r.URL.Path, "/v1/historical/")
		if historical {
			path = "/v1/" + strings.TrimPrefix(path, "/v1/historical/")
		}
		if path == "/v1/logs" || path == "/v1/traces" {
			fx.mu.Lock()
			fx.otlpPaths = append(fx.otlpPaths, r.URL.Path)
			fx.otlpEncodings = append(fx.otlpEncodings, r.Header.Get("Content-Encoding"))
			unrouted := fx.legacyOnly == historical
			throttle := !unrouted && fx.throttleOTLP > 0
			if throttle {
				fx.throttleOTLP--
			}
			fx.mu.Unlock()
			if unrouted {
				http.NotFound(w, r)
				return
			}
			if throttle {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
		}
		switch path {
		case "/v1/auth/user/token":
			fx.mu.Lock()
			status, body, hook := fx.refreshStatus, fx.refreshBody, fx.onRefresh
			fx.mu.Unlock()
			if hook != nil {
				hook(r.Context())
			}
			if status == 0 {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if body != "" {
				_, _ = io.WriteString(w, body)
			}
		case "/v1/ai/sessions", "/v1/ai/sessions/holdings":
			batch := path == "/v1/ai/sessions/holdings"
			proj := r.Header.Get(sendas.ProjectHeader)
			fx.mu.Lock()
			if batch && (fx.batchMissing || r.Method != http.MethodPost) {
				fx.mu.Unlock()
				http.NotFound(w, r)
				return
			}
			fx.holdings++
			fx.holdingsUA = append(fx.holdingsUA, r.UserAgent())
			fx.holdingsVerbs = append(fx.holdingsVerbs, r.Method)
			if !batch {
				fx.holdingsViews = append(fx.holdingsViews, r.URL.Query().Get("view"))
			}
			status, body, held, hook := fx.holdingsStatus[proj], fx.holdingsBody[proj], fx.held[proj], fx.onHoldings
			if fx.throttleHeld > 0 {
				fx.throttleHeld--
				w.Header().Set("Retry-After", "1")
				status = http.StatusTooManyRequests
			}
			fx.mu.Unlock()
			if hook != nil {
				hook(proj)
			}
			if status != 0 {
				if body != "" {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(status)
				if body != "" {
					_, _ = io.WriteString(w, body)
				}
				return
			}
			if held == nil {
				held = []map[string]any{}
			}
			w.Header().Set("Content-Type", "application/json")
			if batch {
				_ = json.NewEncoder(w).Encode(map[string]any{"project_id": proj, "holdings": batchHoldings(t, r, held)})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"project_id": proj,
				"sessions":   held,
				"pagination": map[string]any{"page": 1, "per_page": 200, "total": 0, "total_pages": 1},
			})
		case "/v1/logs":
			body := readOTLPBody(t, r)
			var logs logspb.LogsData
			if err := proto.Unmarshal(body, &logs); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			proj := r.Header.Get(sendas.ProjectHeader)
			fx.mu.Lock()
			status, respBody, hook, ctxHook := fx.logsStatus[proj], fx.logsBody[proj], fx.onLogs, fx.onLogsCtx
			if status == 0 {
				fx.received[proj] = append(fx.received[proj], &logs)
			}
			fx.mu.Unlock()
			if hook != nil {
				hook(proj)
			}
			if ctxHook != nil {
				ctxHook(r.Context(), proj)
			}
			if status != 0 {
				if respBody != "" {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, respBody)
					return
				}
				http.Error(w, "refused", status)
				return
			}
			w.WriteHeader(http.StatusOK)
		case "/v1/traces":
			body := readOTLPBody(t, r)
			fx.mu.Lock()
			fx.traces[r.Header.Get(sendas.ProjectHeader)]++
			fx.traceBodies = append(fx.traceBodies, body)
			fx.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	fx.srv = srv

	t.Setenv("TERMA_API_URL", srv.URL)
	t.Setenv("TERMA_AUTH_URL", srv.URL)
	t.Setenv("TERMA_APP_URL", srv.URL)
	t.Setenv("TERMA_OTLP_URL", srv.URL)

	cred := storedSession(&fakeAuth{srv: srv})
	if err := saveSignIn(cfgDir, cred); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(cfgDir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"claude", "codex"} }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rtState := routing.State{
		Account: cred.Account(),
		Projects: []routing.Project{
			{
				EnrollmentID: "enr-a", ProjectID: "project-a", OrganizationID: "org-a", AuthURL: srv.URL,
				Policy: config.Policy{
					Mode: config.ModeRepo, Repositories: []string{"github.com/acme/repo-a"},
					IncludePrompts: true, IncludeToolContent: true,
					OrganizationID: "org-a", ProjectID: "project-a", AuthURL: srv.URL, FetchedAt: now,
				},
			},
			{
				EnrollmentID: "enr-b", ProjectID: "project-b", OrganizationID: "org-b", AuthURL: srv.URL,
				Policy: config.Policy{
					Mode: config.ModeRepo, Repositories: []string{"github.com/beta/repo-b"},
					IncludePrompts: true, IncludeToolContent: true,
					OrganizationID: "org-b", ProjectID: "project-b", AuthURL: srv.URL, FetchedAt: now,
				},
			},
		},
	}
	if _, err := routing.Replace(stateDir, config.DefaultProfile, nil, cred.Account(), func(s *routing.State) error {
		s.Projects = rtState.Projects
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	markReady(t, stateDir)

	oldTime := now.Add(-4 * time.Hour)
	ccPath := filepath.Join(claudeDir, "projects", "-acme-repo-a", "11111111-1111-1111-1111-111111111111.jsonl")
	if err := os.MkdirAll(filepath.Dir(ccPath), 0o755); err != nil {
		t.Fatal(err)
	}
	ccLines := strings.Join([]string{
		`{"type":"user","uuid":"u1","promptId":"p1","sessionId":"11111111-1111-1111-1111-111111111111","cwd":` + jsonQuote(repoA) + `,"version":"2.1.301","timestamp":"` + oldTime.Format(time.RFC3339Nano) + `","message":{"role":"user","content":"claude prompt repo a"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"11111111-1111-1111-1111-111111111111","cwd":` + jsonQuote(repoA) + `,"version":"2.1.301","timestamp":"` + oldTime.Add(time.Second).Format(time.RFC3339Nano) + `","requestId":"req_cc_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"claude reply repo a"}],"usage":{"input_tokens":80,"output_tokens":20,"cache_read_input_tokens":10,"cache_creation_input_tokens":0}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(ccPath, []byte(ccLines), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(ccPath, oldTime, oldTime)

	cxPath := filepath.Join(codexDir, "sessions", "2026", "11", "25", "rollout-2026-11-25T08-00-00-22222222-2222-2222-2222-222222222222.jsonl")
	if err := os.MkdirAll(filepath.Dir(cxPath), 0o755); err != nil {
		t.Fatal(err)
	}
	cxLines := strings.Join([]string{
		`{"timestamp":"` + oldTime.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"22222222-2222-2222-2222-222222222222","timestamp":"` + oldTime.Format(time.RFC3339Nano) + `","cwd":` + jsonQuote(repoB) + `,"originator":"codex_cli_rs","cli_version":"0.159.3","model_provider":"OpenAI"}}`,
		`{"timestamp":"` + oldTime.Add(time.Second).Format(time.RFC3339Nano) + `","type":"turn_context","payload":{"turn_id":"t1","cwd":` + jsonQuote(repoB) + `,"model":"gpt-6-astra","effort":"high"}}`,
		`{"timestamp":"` + oldTime.Add(2*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"user_message","message":"codex prompt repo b"}}`,
		`{"timestamp":"` + oldTime.Add(3*time.Second).Format(time.RFC3339Nano) + `","type":"token_usage_record","payload":{"usage":{"input_tokens":1000,"cached_input_tokens":200,"output_tokens":50,"reasoning_output_tokens":10,"total_tokens":1050}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(cxPath, []byte(cxLines), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cxPath, oldTime, oldTime)
	fx.ccPath, fx.cxPath, fx.account = ccPath, cxPath, cred.Account()
	return fx
}

func TestHistoryUploadCLIDryRunAndEndToEndBothHarnesses(t *testing.T) {
	fx := newHistoryFixture(t)
	stateDir := fx.stateDir

	out, _, err := termaRun{}.exec(t, "history", "upload", "--dry-run", "-o", "json")
	if err != nil {
		t.Fatalf("dry-run failed: %v\n%s", err, out)
	}
	var drySum history.Summary
	if err := json.Unmarshal([]byte(out), &drySum); err != nil {
		t.Fatalf("unmarshal dry-run json: %v\n%s", err, out)
	}
	if !drySum.DryRun || len(drySum.Planned) != 2 {
		t.Fatalf("dry-run planned = %+v, want 2 routes", drySum)
	}
	if fx.holdingsCalls() != 0 || fx.receivedBy("project-a")+fx.receivedBy("project-b") != 0 {
		t.Fatalf("dry-run touched network: holdings=%d", fx.holdingsCalls())
	}
	if _, err := os.Stat(filepath.Join(stateDir, history.Dir)); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote state dir: %v", err)
	}

	out, _, err = termaRun{}.exec(t, "history", "upload", "--since", "90d")
	if err != nil {
		t.Fatalf("upload failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Sent: 2 session(s)") {
		t.Errorf("unexpected upload summary:\n%s", out)
	}
	if fx.holdingsCalls() != 2 {
		t.Errorf("holdingsCalls = %d, want 2 (once per destination project)", fx.holdingsCalls())
	}
	if fx.receivedBy("project-a") != 1 || fx.receivedBy("project-b") != 1 {
		t.Fatalf("receivedByProject counts: project-a=%d project-b=%d, want 1/1", fx.receivedBy("project-a"), fx.receivedBy("project-b"))
	}
	for proj, batches := range fx.received {
		for _, b := range batches {
			for _, rl := range b.ResourceLogs {
				for _, sl := range rl.ScopeLogs {
					for _, lr := range sl.LogRecords {
						hasHist := false
						for _, kv := range lr.Attributes {
							if kv.Key == semconv.TermaSessionHistoricalKey && kv.Value.GetBoolValue() {
								hasHist = true
							}
						}
						if !hasHist {
							t.Errorf("%s record missing %s=true", proj, semconv.TermaSessionHistoricalKey)
						}
					}
				}
			}
		}
	}

	prevHoldings := fx.holdingsCalls()
	out, _, err = termaRun{}.exec(t, "history", "upload")
	if err != nil {
		t.Fatalf("repeat upload failed: %v\n%s", err, out)
	}
	if fx.holdingsCalls() != prevHoldings || fx.receivedBy("project-a") != 1 || fx.receivedBy("project-b") != 1 {
		t.Fatalf("repeat run sent unexpected requests: holdings=%d->%d", prevHoldings, fx.holdingsCalls())
	}
	if !strings.Contains(out, "Sent: 0 session(s)") || !strings.Contains(out, "already_done=2") {
		t.Errorf("repeat run summary unexpected:\n%s", out)
	}
}

func TestHistoryUploadFailsClosedWithoutRoutingState(t *testing.T) {
	useDirs(t, t.TempDir(), t.TempDir())
	_, _, err := termaRun{}.exec(t, "history", "upload", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "terma setup") {
		t.Fatalf("expected fail-closed error naming terma setup, got: %v", err)
	}
}

func TestHistoryUploadRefusesGitRepositoryOverride(t *testing.T) {
	useDirs(t, t.TempDir(), t.TempDir())
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), ".git"))
	_, _, err := termaRun{}.exec(t, "history", "upload", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "GIT_DIR is set") {
		t.Fatalf("expected a refusal naming GIT_DIR, got: %v", err)
	}
}

func TestHistoryUploadExitsNonZeroOnHoldingsFailure(t *testing.T) {
	cfgDir := t.TempDir()
	stateDir := t.TempDir()
	useDirs(t, cfgDir, stateDir)
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("GROK_HOME", t.TempDir())
	t.Setenv("COPILOT_HOME", t.TempDir())
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("PI_CONFIG_DIR", "")
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("OPENCODE_DB", "")
	t.Setenv("TERMA_API_KEY", "")
	t.Setenv("TERMA_ENV", "")
	t.Setenv("TERMA_PROFILE", "")

	repoA := t.TempDir()
	for _, args := range [][]string{{"init", "-q", repoA}, {"-C", repoA, "remote", "add", "origin", "https://github.com/org-a/repo-a.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer apiSrv.Close()

	t.Setenv("TERMA_API_URL", apiSrv.URL)
	t.Setenv("TERMA_AUTH_URL", apiSrv.URL)
	t.Setenv("TERMA_APP_URL", apiSrv.URL)
	t.Setenv("TERMA_OTLP_URL", apiSrv.URL)

	cred := storedSession(&fakeAuth{srv: apiSrv})
	if err := saveSignIn(cfgDir, cred); err != nil {
		t.Fatal(err)
	}
	if err := config.UpdateProfile(cfgDir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"claude", "codex"} }); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := routing.Replace(stateDir, config.DefaultProfile, nil, cred.Account(), func(s *routing.State) error {
		s.Projects = []routing.Project{{
			EnrollmentID: "enr-a", ProjectID: "project-a", OrganizationID: "org-a", AuthURL: apiSrv.URL,
			Policy: config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/org-a/repo-a"}, IncludePrompts: true, IncludeToolContent: true, OrganizationID: "org-a", ProjectID: "project-a", AuthURL: apiSrv.URL, FetchedAt: now},
		}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	markReady(t, stateDir)

	oldTime := now.Add(-3 * time.Hour)
	clPath := filepath.Join(claudeDir, "projects", "-repo-a", "sess-503.jsonl")
	if err := os.MkdirAll(filepath.Dir(clPath), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","uuid":"u1","sessionId":"sess-503","cwd":` + jsonQuote(repoA) + `,"version":"2.1.0","timestamp":"` + oldTime.Format(time.RFC3339Nano) + `","message":{"role":"user","content":"hello"}}` + "\n"
	if err := os.WriteFile(clPath, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(clPath, oldTime, oldTime)

	out, _, err := termaRun{}.exec(t, "history", "upload")
	if code, ok := exitCodeOf(err); !ok || code != 1 {
		t.Fatalf("expected exit code 1 on holdings 503 failure, got err=%v\nstdout:\n%s", err, out)
	}
	if !strings.Contains(out, "Project issues:") || !strings.Contains(out, "holdings_check_failed=1") {
		t.Errorf("expected summary with Project issues and holdings_check_failed=1:\n%s", out)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestRenderHistorySummaryExplainsMissingCwd(t *testing.T) {
	t.Parallel()
	for _, dry := range []bool{true, false} {
		var b strings.Builder
		renderHistorySummary(&b, history.Summary{DryRun: dry, SkippedSegments: map[string]int{history.SkipMissingCwd: 5}})
		if !strings.Contains(b.String(), "missing_cwd=5\nmissing_cwd counts parts of sessions") {
			t.Errorf("missing folder explanation absent from summary: %s", b.String())
		}
		b.Reset()
		renderHistorySummary(&b, history.Summary{DryRun: dry, SkippedSegments: map[string]int{history.SkipNoCwd: 1}})
		if strings.Contains(b.String(), "missing_cwd") {
			t.Errorf("unexpected missing folder explanation in summary: %s", b.String())
		}
	}
}

func TestRenderHistorySummaryNamesUnreadablePaths(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	renderHistorySummary(&b, history.Summary{
		SkippedSessions: map[string]int{history.SkipUnreadable: 4},
		Unreadable:      []string{"/home/u/.codex/sessions/2026/rollout-x.jsonl", "/home/u/.claude/projects/p/s/subagents"},
	})
	want := "Could not read: /home/u/.codex/sessions/2026/rollout-x.jsonl, /home/u/.claude/projects/p/s/subagents (sessions that may depend on them were skipped)\n"
	if !strings.Contains(b.String(), "Skipped sessions: unreadable=4\n"+want) {
		t.Errorf("summary output:\n%s\nwant it to contain:\n%s", b.String(), want)
	}
}

func TestRenderHistorySummaryNamesRetryFailed(t *testing.T) {
	t.Parallel()
	const hint = "Run `terma history upload --retry-failed` to try failed sessions again."
	for name, sum := range map[string]history.Summary{
		"failed now":        {Failed: []history.FailedSession{{SessionID: "s-1", Reason: "HTTP 400"}}},
		"failed previously": {SkippedSessions: map[string]int{history.SkipFailedPreviously: 1}},
	} {
		var b strings.Builder
		renderHistorySummary(&b, sum)
		if !strings.Contains(b.String(), hint) {
			t.Errorf("%s: summary does not say how to retry:\n%s", name, b.String())
		}
	}
	var b strings.Builder
	renderHistorySummary(&b, history.Summary{SentSessions: 1})
	if strings.Contains(b.String(), "--retry-failed") {
		t.Errorf("summary without failures mentions --retry-failed:\n%s", b.String())
	}
}

func TestHistoryUploadHasRetryFailedFlag(t *testing.T) {
	useDirs(t, t.TempDir(), t.TempDir())
	help, _, err := termaRun{}.exec(t, "history", "upload", "--help")
	if err != nil || !strings.Contains(help, "--retry-failed") {
		t.Fatalf("`terma history upload --help` (%v) does not list --retry-failed:\n%s", err, help)
	}
}

func TestReloadHistoryStateFailsWhenProfileChanges(t *testing.T) {
	useDirs(t, t.TempDir(), t.TempDir())
	markReady(t, testApp.stateDir)
	t.Setenv("TERMA_PROFILE", "")
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	lane := testApp.profileLane(cfg)
	_, gen := testApp.signInSource(cfg).Lane()
	if _, err := testApp.reloadHistoryState(cfg.ProfileName, lane, gen, false, ""); err == nil || strings.Contains(err.Error(), "profile changed") {
		t.Fatalf("same profile, no routing state: %v, want a routing-state error", err)
	}
	t.Setenv("TERMA_PROFILE", "other")
	if _, err := testApp.reloadHistoryState(cfg.ProfileName, lane, gen, false, ""); err == nil || !strings.Contains(err.Error(), "active profile changed") {
		t.Fatalf("after a profile switch: %v, want active profile changed", err)
	}
}

func TestReloadHistoryStateFailsWhenTheSignInChangedAndCameBack(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	markReady(t, testApp.stateDir)
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	lane := testApp.profileLane(cfg)
	_, gen := testApp.signInSource(cfg).Lane()
	if lane != auth.AccountKey(f.srv.URL, "u-1") {
		t.Fatalf("lane = %q, want u-1's", lane)
	}
	if _, err := routing.Replace(testApp.stateDir, cfg.ProfileName, nil, lane, func(*routing.State) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := testApp.reloadHistoryState(cfg.ProfileName, lane, gen, false, ""); err != nil {
		t.Fatalf("nothing changed: %v, want the routing state", err)
	}
	if err := saveSignIn(testApp.dir, storedSessionOf(f, "u-2")); err != nil {
		t.Fatal(err)
	}
	if err := saveSignIn(testApp.dir, storedSession(f)); err != nil {
		t.Fatal(err)
	}
	if cfg, err = testApp.loadConfig(); err != nil {
		t.Fatal(err)
	}
	if got := testApp.profileLane(cfg); got != lane {
		t.Fatalf("after a switch and back, lane = %q, want %q", got, lane)
	}
	if _, err := testApp.reloadHistoryState(cfg.ProfileName, lane, gen, false, ""); err == nil || err.Error() != "active sign-in changed during upload" {
		t.Fatalf("after a switch and back: %v, want active sign-in changed during upload", err)
	}
}

func TestHistoryUploadPiSessionsAndAnUnverifiableFork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Pi is not set up on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	fx := newHistoryFixture(t)
	if err := config.UpdateProfile(fx.cfgDir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"claude", "codex", "pi"} }); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-4 * time.Hour)
	writePi := func(dir, id, header string) {
		t.Helper()
		path := filepath.Join(dir, "2026-11-27T10-00-00-000Z_"+id+".jsonl")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		lines := header + "\n" +
			`{"type":"model_change","id":"m1","parentId":null,"timestamp":"2026-11-27T10:00:00.100Z","provider":"fake","modelId":"m"}` + "\n" +
			`{"type":"message","id":"u1","parentId":"m1","timestamp":"2026-11-27T10:00:01.000Z","message":{"role":"user","content":"pi prompt"}}` + "\n" +
			`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-11-27T10:00:02.000Z","message":{"role":"assistant","content":[{"type":"text","text":"pi reply"}],"provider":"fake","model":"m","usage":{"input":3,"output":1},"stopReason":"stop","timestamp":1795773602000}}` + "\n"
		if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(path, old, old)
	}
	piProj := filepath.Join(os.Getenv("PI_CODING_AGENT_DIR"), "sessions", "--repo-a--")
	writePi(piProj, "pi-one", `{"type":"session","version":3,"id":"pi-one","timestamp":"2026-11-27T10:00:00.000Z","cwd":`+jsonQuote(fx.repoA)+`}`)
	writePi(piProj, "pi-fork", `{"type":"session","version":3,"id":"pi-fork","timestamp":"2026-11-27T10:00:00.000Z","cwd":`+jsonQuote(fx.repoA)+`,"parentSession":"/gone/source.jsonl"}`)
	writePi(filepath.Join(home, ".pi", "agent", "sessions", "--repo-a--"), "home-canary", `{"type":"session","version":3,"id":"home-canary","timestamp":"2026-11-27T10:00:00.000Z","cwd":`+jsonQuote(fx.repoA)+`}`)

	out, _, err := termaRun{}.exec(t, "history", "upload", "-o", "json")
	if err != nil {
		t.Fatalf("an unverifiable fork fails the upload: %v\n%s", err, out)
	}
	var sum history.Summary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if sum.SentSessions != 3 || sum.SkippedSessions[history.SkipUnreadable] != 1 || sum.SkippedSessions[history.SkipMissingFile] != 0 {
		t.Errorf("sent %d, skipped %v; want Claude, Codex and pi-one sent, the fork unreadable", sum.SentSessions, sum.SkippedSessions)
	}
	fx.mu.Lock()
	traces := fx.traces["project-a"]
	fx.mu.Unlock()
	if traces != 1 {
		t.Errorf("trace posts to project-a = %d, want 1 (pi-one)", traces)
	}
	if strings.Contains(out, "home-canary") {
		t.Errorf("a transcript in the developer's own home was read")
	}
}

func TestHistoryUploadDefaultsToAllHistory(t *testing.T) {
	fx := newHistoryFixture(t)
	if got := testApp.newHistoryUploadCommand().Flags().Lookup("since").DefValue; got != "all" {
		t.Fatalf("--since default = %q, want all", got)
	}
	old := time.Now().Add(-45 * 24 * time.Hour)
	for _, p := range []string{fx.ccPath, fx.cxPath} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	out, _, err := termaRun{}.exec(t, "history", "upload", "--since", "30d", "-o", "json")
	if err != nil {
		t.Fatalf("--since 30d upload: %v\n%s", err, out)
	}
	var sum history.Summary
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if sum.SentSessions != 0 || sum.SkippedSessions[history.SkipOutsideSince] != 2 {
		t.Fatalf("--since 30d sent %d, outside_since=%d, want 0 and 2 for 45-day-old sessions\n%s", sum.SentSessions, sum.SkippedSessions[history.SkipOutsideSince], out)
	}
	out, _, err = termaRun{}.exec(t, "history", "upload", "-o", "json")
	if err != nil {
		t.Fatalf("default upload: %v\n%s", err, out)
	}
	sum = history.Summary{}
	if err := json.Unmarshal([]byte(out), &sum); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if sum.SentSessions != 2 || fx.receivedBy("project-a") != 1 || fx.receivedBy("project-b") != 1 {
		t.Fatalf("default run sent %d (project-a=%d project-b=%d), want both 45-day-old sessions\n%s", sum.SentSessions, fx.receivedBy("project-a"), fx.receivedBy("project-b"), out)
	}
}

func TestHistoryUploadUsesHistoricalRoutesAndUserAgent(t *testing.T) {
	fx := newHistoryFixture(t)
	out, _, err := termaRun{}.exec(t, "history", "upload")
	if err != nil {
		t.Fatalf("upload: %v\n%s", err, out)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.otlpPaths) == 0 || len(fx.holdingsUA) != 2 {
		t.Fatalf("otlp=%v holdingsUA=%v, want sends and two holdings checks", fx.otlpPaths, fx.holdingsUA)
	}
	for _, p := range fx.otlpPaths {
		if !strings.HasPrefix(p, "/v1/historical/") {
			t.Errorf("upload went to %s, want /v1/historical/*", p)
		}
	}
	for _, ua := range fx.holdingsUA {
		if !strings.HasPrefix(ua, "terma-history/") {
			t.Errorf("holdings User-Agent = %q, want terma-history/*", ua)
		}
	}
	for _, v := range fx.holdingsVerbs {
		if v != http.MethodPost {
			t.Errorf("holdings used %s, want the batch POST", v)
		}
	}
	if !slices.Contains(fx.otlpEncodings, "gzip") {
		t.Errorf("OTLP encodings = %q, want history bodies sent gzipped", fx.otlpEncodings)
	}
}

func TestHistoryUploadSendsSeveralSessionsAtOnce(t *testing.T) {
	fx := newHistoryFixture(t)
	old := time.Now().Add(-4 * time.Hour)
	for i := range 10 {
		sid := fmt.Sprintf("33333333-3333-4333-8333-%012d", i)
		p := filepath.Join(fx.claudeDir, "projects", "-acme-repo-a", sid+".jsonl")
		if err := os.WriteFile(p, []byte(makeClaudeTranscript(sid, fx.repoA, old)), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, old, old)
	}
	var inFlight, peak atomic.Int32
	fx.answer(func(f *historyFixture) {
		f.onLogs = func(string) {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for prev := peak.Load(); cur > prev && !peak.CompareAndSwap(prev, cur); prev = peak.Load() {
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	out, _, err := termaRun{}.exec(t, "history", "upload")
	if err != nil {
		t.Fatalf("upload: %v\n%s", err, out)
	}
	if fx.receivedBy("project-a") != 11 || peak.Load() < 2 || peak.Load() > history.UploadWorkers {
		t.Fatalf("project-a received %d, peak in flight %d; want 11 sessions sent with 2..%d at once\n%s", fx.receivedBy("project-a"), peak.Load(), history.UploadWorkers, out)
	}
}

func TestHistoryUploadFallsBackToLegacyRoutesOnce(t *testing.T) {
	fx := newHistoryFixture(t)
	fx.answer(func(f *historyFixture) { f.legacyOnly = true })
	out, _, err := termaRun{}.exec(t, "history", "upload")
	if err != nil {
		t.Fatalf("upload: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Sent: 2 session(s)") || fx.receivedBy("project-a") != 1 || fx.receivedBy("project-b") != 1 {
		t.Fatalf("legacy-only server: project-a=%d project-b=%d\n%s", fx.receivedBy("project-a"), fx.receivedBy("project-b"), out)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	historical := 0
	for _, p := range fx.otlpPaths {
		if strings.HasPrefix(p, "/v1/historical/") {
			historical++
		}
	}
	if historical != 1 || len(fx.otlpPaths) < 3 {
		t.Fatalf("paths = %v, want one historical 404 then only legacy routes", fx.otlpPaths)
	}
}

func TestFormatRetryWaitTTY(t *testing.T) {
	t.Parallel()
	got := formatRetryWaitTTY(history.RetryWaitEvent{Phase: "upload", Status: 429, Wait: 45 * time.Second, Elapsed: 30 * time.Second})
	if got != "  server answered HTTP 429; waiting 45s before retrying upload (30s so far)...\n" {
		t.Errorf("throttle line = %q", got)
	}
	got = formatRetryWaitTTY(history.RetryWaitEvent{Phase: "holdings", Elapsed: time.Minute})
	if got != "  still waiting on the server (holdings, 1m0s so far)...\n" {
		t.Errorf("in-flight line = %q", got)
	}
}

func batchHoldings(t *testing.T, r *http.Request, held []map[string]any) []map[string]any {
	t.Helper()
	var req struct {
		SessionIDs []string `json:"session_ids"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || len(req.SessionIDs) == 0 {
		t.Errorf("holdings batch body: %v (%d ids)", err, len(req.SessionIDs))
	}
	asked := map[string]bool{}
	for _, id := range req.SessionIDs {
		asked[id] = true
	}
	out := []map[string]any{}
	for _, h := range held {
		if id, _ := h["session_id"].(string); asked[id] {
			out = append(out, map[string]any{"source_system": h["source_system"], "session_id": id})
		}
	}
	return out
}

func TestHistoryUploadFallsBackToTheSessionListOnAnOlderServer(t *testing.T) {
	fx := newHistoryFixture(t)
	fx.answer(func(f *historyFixture) { f.batchMissing = true })
	out, _, err := termaRun{}.exec(t, "history", "upload")
	if err != nil {
		t.Fatalf("upload: %v\n%s", err, out)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if len(fx.holdingsViews) == 0 || len(fx.otlpPaths) == 0 {
		t.Fatalf("views=%v otlp=%v, want the legacy GET holdings check and sends", fx.holdingsViews, fx.otlpPaths)
	}
	for _, v := range fx.holdingsViews {
		if v != "basic" {
			t.Errorf("holdings view = %q, want basic", v)
		}
	}
}

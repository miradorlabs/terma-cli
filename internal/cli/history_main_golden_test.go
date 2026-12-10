package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type mainGoldenEnv struct {
	cfgDir   string
	stateDir string
	repoA    string
	repoB    string
	srv      *httptest.Server
	ccPath   string
	cxPath   string
	account  string

	mu             sync.Mutex
	received       map[string]int
	holdingsStatus map[string]int
	holdingsBody   map[string]string
	logsStatus     map[string]int
	logsBody       map[string]string
	refreshStatus  int
	refreshBody    string
	onHoldings     func(proj string)
}

func newMainGoldenEnv(t *testing.T) *mainGoldenEnv {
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

	env := &mainGoldenEnv{
		cfgDir:   cfgDir,
		stateDir: stateDir,
		repoA:    repoA,
		repoB:    repoB,
		received: map[string]int{},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/user/token":
			env.mu.Lock()
			status, body := env.refreshStatus, env.refreshBody
			env.mu.Unlock()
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
			proj := r.Header.Get(sendas.ProjectHeader)
			env.mu.Lock()
			status, body, hook := env.holdingsStatus[proj], env.holdingsBody[proj], env.onHoldings
			env.mu.Unlock()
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
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost {
				_ = json.NewEncoder(w).Encode(map[string]any{"project_id": proj, "holdings": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"project_id": proj,
				"sessions":   []any{},
				"pagination": map[string]any{"page": 1, "per_page": 200, "total": 0, "total_pages": 1},
			})
		case "/v1/historical/logs":
			body := readOTLPBody(t, r)
			var logs logspb.LogsData
			if err := proto.Unmarshal(body, &logs); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			proj := r.Header.Get(sendas.ProjectHeader)
			env.mu.Lock()
			status, respBody := env.logsStatus[proj], env.logsBody[proj]
			if status == 0 {
				env.received[proj]++
			}
			env.mu.Unlock()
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
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	env.srv = srv

	t.Setenv("TERMA_API_URL", srv.URL)
	t.Setenv("TERMA_AUTH_URL", srv.URL)
	t.Setenv("TERMA_APP_URL", srv.URL)
	t.Setenv("TERMA_OTLP_URL", srv.URL)

	if err := config.UpdateFile(cfgDir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
		t.Fatal(err)
	}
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
	if _, err := routing.Replace(stateDir, config.DefaultProfile, nil, rtState.Account, func(s *routing.State) error {
		s.Projects = rtState.Projects
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	markReady(t, stateDir)

	oldTime := now.Add(-4 * time.Hour)
	ccDir := filepath.Join(claudeDir, "projects", "-acme-repo-a")
	if err := os.MkdirAll(ccDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ccPath := filepath.Join(ccDir, "11111111-1111-1111-1111-111111111111.jsonl")
	ccContent := makeClaudeTranscript("11111111-1111-1111-1111-111111111111", repoA, oldTime)
	if err := os.WriteFile(ccPath, []byte(ccContent), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(ccPath, oldTime, oldTime)

	cxDir := filepath.Join(codexDir, "sessions", "2026", "11", "25")
	if err := os.MkdirAll(cxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cxPath := filepath.Join(cxDir, "rollout-2026-11-25-22222222-2222-2222-2222-222222222222.jsonl")
	cxLines := []string{
		`{"timestamp":"` + oldTime.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"22222222-2222-2222-2222-222222222222","timestamp":"` + oldTime.Format(time.RFC3339Nano) + `","cwd":` + jsonQuote(repoB) + `,"cli_version":"0.121.0"}}`,
		`{"timestamp":"` + oldTime.Add(time.Second).Format(time.RFC3339Nano) + `","type":"turn_context","payload":{"cwd":` + jsonQuote(repoB) + `,"model":"gpt-5.4-codex"}}`,
		`{"timestamp":"` + oldTime.Add(2*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"user_message","message":"ship it"}}`,
		`{"timestamp":"` + oldTime.Add(3*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"agent_message","message":"done"}}`,
		`{"timestamp":"` + oldTime.Add(4*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":8,"output_tokens":4}}}}`,
	}
	if err := os.WriteFile(cxPath, []byte(strings.Join(cxLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(cxPath, oldTime, oldTime)

	env.ccPath, env.cxPath, env.account = ccPath, cxPath, cred.Account()
	return env
}

func makeClaudeTranscript(sid, repo string, at time.Time) string {
	return strings.Join([]string{
		`{"type":"user","uuid":"u1","promptId":"p1","sessionId":"` + sid + `","cwd":` + jsonQuote(repo) + `,"version":"2.1.301","timestamp":"` + at.Format(time.RFC3339Nano) + `","message":{"role":"user","content":"hello"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"` + sid + `","cwd":` + jsonQuote(repo) + `,"version":"2.1.301","timestamp":"` + at.Add(time.Second).Format(time.RFC3339Nano) + `","requestId":"req_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"world"}],"usage":{"input_tokens":10,"output_tokens":5}}}`,
	}, "\n") + "\n"
}

type blockingDiscoverAgent struct {
	onDiscover func()
}

func (blockingDiscoverAgent) Name() string                      { return "claude" }
func (blockingDiscoverAgent) DisplayName() string               { return "Claude Code" }
func (blockingDiscoverAgent) Installed(context.Context) bool    { return true }
func (blockingDiscoverAgent) Events() map[string]agents.Handler { return nil }
func (blockingDiscoverAgent) FlushAfter() []string              { return nil }
func (blockingDiscoverAgent) SourceSystem() string              { return "claude" }
func (a blockingDiscoverAgent) DiscoverHistory(ctx context.Context, _ agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	if a.onDiscover != nil {
		a.onDiscover()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (blockingDiscoverAgent) ReadHistory(context.Context, agents.HistoryFile, agents.HistoryReadOptions, func(agents.HistorySegment) error) error {
	return nil
}

type cancelOnFinalReadAgent struct {
	agents.Agent
	src     agents.HistorySource
	onFinal func()
}

func (a cancelOnFinalReadAgent) SourceSystem() string { return a.src.SourceSystem() }
func (a cancelOnFinalReadAgent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	return a.src.DiscoverHistory(ctx, opts)
}
func (a cancelOnFinalReadAgent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if !opts.IncludeSupplemental {
		return a.src.ReadHistory(ctx, file, opts, emit)
	}
	return a.src.ReadHistory(context.Background(), file, opts, func(seg agents.HistorySegment) error {
		if a.onFinal != nil {
			a.onFinal()
		}
		return emit(seg)
	})
}

type mainGoldenCase struct {
	name  string
	args  []string
	setup func(t *testing.T, env *mainGoldenEnv)
	run   func(t *testing.T, env *mainGoldenEnv, args []string) (stdout, stderr string, err error)
}

func allMainGoldenCases() []mainGoldenCase {
	return []mainGoldenCase{
		{
			name: "sign-out during project B holdings",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				env.mu.Lock()
				env.onHoldings = func(proj string) {
					if proj == "project-b" {
						_ = auth.DeleteCredential(env.cfgDir, config.DefaultProfile)
					}
				}
				env.mu.Unlock()
			},
		},
		{
			name: "resumed plus candidate with holdings 503",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				if err := os.Remove(env.cxPath); err != nil {
					t.Fatal(err)
				}
				oldTime := time.Now().UTC().Add(-3 * time.Hour)
				p2 := filepath.Join(filepath.Dir(env.ccPath), "11111111-1111-1111-1111-111111111112.jsonl")
				if err := os.WriteFile(p2, []byte(makeClaudeTranscript("11111111-1111-1111-1111-111111111112", env.repoA, oldTime)), 0o600); err != nil {
					t.Fatal(err)
				}
				_ = os.Chtimes(p2, oldTime, oldTime)
				rs := history.NewRouteState(env.account, config.DefaultProfile, "enr-a", "project-a")
				rs.MarkInProgress("claude", "11111111-1111-1111-1111-111111111111", time.Now().Add(-time.Hour), 3, 100, time.Time{})
				if err := history.SaveState(env.stateDir, rs); err != nil {
					t.Fatal(err)
				}
				env.mu.Lock()
				env.holdingsStatus = map[string]int{"project-a": http.StatusInternalServerError}
				env.mu.Unlock()
			},
		},
		{
			name:  "successful two-project upload",
			setup: func(*testing.T, *mainGoldenEnv) {},
		},
		{
			name: "late ORG_NOT_ACCESSIBLE on project B",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				if _, err := routing.Update(env.stateDir, config.DefaultProfile, routing.Expect{Account: env.account}, func(s *routing.State) error {
					for i := range s.Projects {
						s.Projects[i].OrganizationID = "org-shared"
						s.Projects[i].Policy.OrganizationID = "org-shared"
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				env.mu.Lock()
				env.holdingsStatus = map[string]int{"project-b": http.StatusForbidden}
				env.holdingsBody = map[string]string{"project-b": `{"error":{"code":"PERMISSION_DENIED","reason":"ORG_NOT_ACCESSIBLE","message":"organization is not accessible"}}`}
				env.mu.Unlock()
			},
		},
		{
			name: "project A first send returns SIGN_IN_RETIRED",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				env.mu.Lock()
				env.logsStatus = map[string]int{"project-a": http.StatusUnauthorized}
				env.logsBody = map[string]string{"project-a": `{"message":"sign-in retired","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`}
				env.mu.Unlock()
			},
		},
		{
			name: "discovery-blocked resumable outside since",
			args: []string{"--since", "24h"},
			setup: func(t *testing.T, env *mainGoldenEnv) {
				if err := os.Remove(env.cxPath); err != nil {
					t.Fatal(err)
				}
				veryOld := time.Now().UTC().Add(-10 * 24 * time.Hour)
				if err := os.Chtimes(env.ccPath, veryOld, veryOld); err != nil {
					t.Fatal(err)
				}
				rs := history.NewRouteState(env.account, config.DefaultProfile, "enr-a", "project-a")
				rs.MarkInProgress("claude", "11111111-1111-1111-1111-111111111111", time.Now().Add(-time.Hour), 3, 100, time.Time{})
				if err := history.SaveState(env.stateDir, rs); err != nil {
					t.Fatal(err)
				}
				if _, err := routing.Update(env.stateDir, config.DefaultProfile, routing.Expect{Account: env.account}, func(s *routing.State) error {
					for i := range s.Projects {
						if s.Projects[i].ProjectID == "project-a" {
							s.Projects[i].Refusals = 1
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "refused refresh at holdings",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				cred := storedSession(&fakeAuth{srv: env.srv})
				cred.ExpiresAt = time.Now().Add(-time.Hour)
				if err := saveSignIn(env.cfgDir, cred); err != nil {
					t.Fatal(err)
				}
				env.mu.Lock()
				env.refreshStatus = http.StatusUnauthorized
				env.refreshBody = `{"error":{"code":"UNAUTHENTICATED","message":"refresh token expired"}}`
				env.mu.Unlock()
			},
		},
		{
			name: "no token at send",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				if err := os.Remove(env.cxPath); err != nil {
					t.Fatal(err)
				}
				rs := history.NewRouteState(env.account, config.DefaultProfile, "enr-a", "project-a")
				rs.MarkInProgress("claude", "11111111-1111-1111-1111-111111111111", time.Now().Add(-time.Hour), 3, 100, time.Time{})
				if err := history.SaveState(env.stateDir, rs); err != nil {
					t.Fatal(err)
				}
				cred := storedSession(&fakeAuth{srv: env.srv})
				cred.ExpiresAt = time.Now().Add(-time.Hour)
				if err := saveSignIn(env.cfgDir, cred); err != nil {
					t.Fatal(err)
				}
				env.mu.Lock()
				env.refreshStatus = http.StatusUnauthorized
				env.refreshBody = `{"error":{"code":"UNAUTHENTICATED","message":"refresh revoked"}}`
				env.mu.Unlock()
			},
		},
		{
			name: "discovery-blocked in window",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				if err := os.Remove(env.cxPath); err != nil {
					t.Fatal(err)
				}
				if _, err := routing.Update(env.stateDir, config.DefaultProfile, routing.Expect{Account: env.account}, func(s *routing.State) error {
					for i := range s.Projects {
						if s.Projects[i].ProjectID == "project-a" {
							s.Projects[i].Refusals = 1
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "stored earlier failure",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				if err := os.Remove(env.cxPath); err != nil {
					t.Fatal(err)
				}
				rs := history.NewRouteState(env.account, config.DefaultProfile, "enr-a", "project-a")
				rs.MarkFailed("claude", "11111111-1111-1111-1111-111111111111", time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC), "HTTP 400: bad payload", 2)
				if err := history.SaveState(env.stateDir, rs); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:  "cancel during discovery walk",
			setup: func(*testing.T, *mainGoldenEnv) {},
			run: func(t *testing.T, env *mainGoldenEnv, args []string) (string, string, error) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				app := New(func(string) *agents.Registry {
					a := blockingDiscoverAgent{onDiscover: cancel}
					return agents.New(a).Support(a)
				}, "dev")
				app.configure(env.cfgDir, env.stateDir)
				root := app.NewRootCommand()
				root.PersistentPostRun = nil
				var out, errOut bytes.Buffer
				root.SetOut(&out)
				root.SetErr(&errOut)
				root.SetArgs(args)
				err := root.ExecuteContext(ctx)
				return out.String(), errOut.String(), err
			},
		},
		{
			name: "cancel during final segment git lookup",
			setup: func(t *testing.T, env *mainGoldenEnv) {
				if err := os.Remove(env.cxPath); err != nil {
					t.Fatal(err)
				}
			},
			run: func(t *testing.T, env *mainGoldenEnv, args []string) (string, string, error) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var claudeAgent agents.Agent
				var claudeSrc agents.HistorySource
				for _, a := range testApp.agents.Supported() {
					if a.Name() == "claude" {
						claudeAgent = a
						claudeSrc, _ = a.(agents.HistorySource)
					}
				}
				if claudeAgent == nil || claudeSrc == nil {
					t.Fatal("claude history source not registered")
				}
				app := New(func(string) *agents.Registry {
					a := cancelOnFinalReadAgent{Agent: claudeAgent, src: claudeSrc, onFinal: cancel}
					return agents.New(a).Support(a)
				}, "dev")
				app.configure(env.cfgDir, env.stateDir)
				root := app.NewRootCommand()
				root.PersistentPostRun = nil
				var out, errOut bytes.Buffer
				root.SetOut(&out)
				root.SetErr(&errOut)
				root.SetArgs(args)
				err := root.ExecuteContext(ctx)
				return out.String(), errOut.String(), err
			},
		},
	}
}

var (
	goldenJSONSizeRe  = regexp.MustCompile(`"(estimated_bytes|sent_bytes)": [1-9][0-9]*`)
	goldenTextBytesRe = regexp.MustCompile(`(records, )([1-9][0-9.]* (?:B|KiB|MiB))`)
)

func normalizeGolden(s string) string {
	s = goldenJSONSizeRe.ReplaceAllString(s, `"$1": N`)
	s = goldenTextBytesRe.ReplaceAllString(s, `${1}N B`)
	return s
}

type mainGoldenExpect struct {
	exitCode    int
	wantErr     error
	wantErrText string
	textStdout  string
	textStderr  string
	jsonStdout  string
	jsonStderr  string
}

func TestHistoryUploadD1TextAndJSONMatchMain(t *testing.T) {
	goldens := map[string]mainGoldenExpect{
		"sign-out during project B holdings": {
			exitCode: 1,
			textStdout: "Sent: 1 session(s), 3 records, N B\n" +
				"Skipped sessions: deselected=1\n" +
				"Project issues:\n" +
				"  - project-b (1 skipped): active sign-in account changed during upload\n",
			textStderr: "Checking project-a (1 session(s))...\n" +
				"  [1/1] uploaded claude:11111111-1111-1111-1111-111111111111 to project-a (3 records, N B)\n" +
				"Checking project-b (1 session(s))...\n" +
				"  skipped project-b: active sign-in account changed during upload\n",
			jsonStdout: `{
  "discovered_files": 2,
  "sent_sessions": 1,
  "sent_records": 3,
  "sent_bytes": N,
  "planned": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    },
    {
      "enrollment_id": "enr-b",
      "project_id": "project-b",
      "project_label": "project-b",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    }
  ],
  "skipped_sessions": {
    "deselected": 1
  },
  "project_issues": [
    {
      "enrollment_id": "enr-b",
      "project_id": "project-b",
      "project_label": "project-b",
      "skipped": 1,
      "reason": "active sign-in account changed during upload"
    }
  ]
}
`,
		},
		"resumed plus candidate with holdings 503": {
			exitCode: 1,
			textStdout: "Sent: 1 session(s), 3 records, N B\n" +
				"Skipped sessions: holdings_check_failed=1\n" +
				"Project issues:\n" +
				"  - project-a (1 skipped): holdings check failed: Internal Server Error (status 500)\n",
			textStderr: "  [1/1] uploaded claude:11111111-1111-1111-1111-111111111111 to project-a (3 records, N B)\n" +
				"Checking project-a (1 session(s))...\n" +
				"  skipped project-a: holdings check failed: Internal Server Error (status 500)\n",
			jsonStdout: `{
  "discovered_files": 2,
  "sent_sessions": 1,
  "sent_records": 3,
  "sent_bytes": N,
  "planned": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "sessions": 2,
      "resume_sessions": 1,
      "records": 6,
      "estimated_bytes": 0
    }
  ],
  "skipped_sessions": {
    "holdings_check_failed": 1
  },
  "project_issues": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "skipped": 1,
      "reason": "holdings check failed: Internal Server Error (status 500)"
    }
  ]
}
`,
		},
		"successful two-project upload": {
			exitCode:   0,
			textStdout: "Sent: 2 session(s), 6 records, N B\n",
			textStderr: "Checking project-a (1 session(s))...\n" +
				"  [1/1] uploaded claude:11111111-1111-1111-1111-111111111111 to project-a (3 records, N B)\n" +
				"Checking project-b (1 session(s))...\n" +
				"  [1/1] uploaded codex:22222222-2222-2222-2222-222222222222 to project-b (3 records, N B)\n",
			jsonStdout: `{
  "discovered_files": 2,
  "sent_sessions": 2,
  "sent_records": 6,
  "sent_bytes": N,
  "planned": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    },
    {
      "enrollment_id": "enr-b",
      "project_id": "project-b",
      "project_label": "project-b",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    }
  ]
}
`,
		},
		"late ORG_NOT_ACCESSIBLE on project B": {
			exitCode: 1,
			textStdout: "Sent: 1 session(s), 3 records, N B\n" +
				"Skipped sessions: org_access_lost=1\n" +
				"Project issues:\n" +
				"  - project-b (1 skipped): organization is not accessible (PERMISSION_DENIED, ORG_NOT_ACCESSIBLE)\n",
			textStderr: "Checking project-a (1 session(s))...\n" +
				"  [1/1] uploaded claude:11111111-1111-1111-1111-111111111111 to project-a (3 records, N B)\n" +
				"Checking project-b (1 session(s))...\n" +
				"  skipped project-b: organization is not accessible (PERMISSION_DENIED, ORG_NOT_ACCESSIBLE)\n",
			jsonStdout: `{
  "discovered_files": 2,
  "sent_sessions": 1,
  "sent_records": 3,
  "sent_bytes": N,
  "planned": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    },
    {
      "enrollment_id": "enr-b",
      "project_id": "project-b",
      "project_label": "project-b",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    }
  ],
  "skipped_sessions": {
    "org_access_lost": 1
  },
  "project_issues": [
    {
      "enrollment_id": "enr-b",
      "project_id": "project-b",
      "project_label": "project-b",
      "skipped": 1,
      "reason": "organization is not accessible (PERMISSION_DENIED, ORG_NOT_ACCESSIBLE)"
    }
  ]
}
`,
		},
		"project A first send returns SIGN_IN_RETIRED": {
			exitCode:   1,
			wantErr:    auth.ErrSignInRetired,
			textStdout: "Sent: 0 session(s), 0 records, 0 B\n",
			textStderr: "Checking project-a (1 session(s))...\n",
			jsonStdout: `{
  "discovered_files": 2,
  "sent_sessions": 0,
  "sent_records": 0,
  "sent_bytes": 0,
  "planned": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    }
  ]
}
`,
		},
		"discovery-blocked resumable outside since": {
			exitCode:   0,
			textStdout: "Sent: 0 session(s), 0 records, 0 B\n",
			jsonStdout: `{
  "discovered_files": 1,
  "sent_sessions": 0,
  "sent_records": 0,
  "sent_bytes": 0
}
`,
		},
		"refused refresh at holdings": {
			exitCode: 1,
			textStdout: "Sent: 0 session(s), 0 records, 0 B\n" +
				"Skipped sessions: deselected=1, holdings_check_failed=1\n" +
				"Project issues:\n" +
				"  - project-a (1 skipped): holdings check failed: not logged in: refresh token expired (UNAUTHENTICATED): session expired, run `terma setup`\n" +
				"  - project-b (1 skipped): active sign-in account changed during upload\n",
			textStderr: "Checking project-a (1 session(s))...\n" +
				"  skipped project-a: holdings check failed: not logged in: refresh token expired (UNAUTHENTICATED): session expired, run `terma setup`\n" +
				"  skipped project-b: active sign-in account changed during upload\n",
			jsonStdout: `{
  "discovered_files": 2,
  "sent_sessions": 0,
  "sent_records": 0,
  "sent_bytes": 0,
  "planned": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    },
    {
      "enrollment_id": "enr-b",
      "project_id": "project-b",
      "project_label": "project-b",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    }
  ],
  "skipped_sessions": {
    "deselected": 1,
    "holdings_check_failed": 1
  },
  "project_issues": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "skipped": 1,
      "reason": "holdings check failed: not logged in: refresh token expired (UNAUTHENTICATED): session expired, run ` + "`terma setup`" + `"
    },
    {
      "enrollment_id": "enr-b",
      "project_id": "project-b",
      "project_label": "project-b",
      "skipped": 1,
      "reason": "active sign-in account changed during upload"
    }
  ]
}
`,
		},
		"no token at send": {
			exitCode: 1,
			textStdout: "Sent: 0 session(s), 0 records, 0 B\n" +
				"Skipped sessions: send_failed=1\n" +
				"Project issues:\n" +
				"  - project-a (1 skipped): no active sign-in token for this account\n",
			textStderr: "  skipped project-a: no active sign-in token for this account\n",
			jsonStdout: `{
  "discovered_files": 1,
  "sent_sessions": 0,
  "sent_records": 0,
  "sent_bytes": 0,
  "planned": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "sessions": 1,
      "resume_sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    }
  ],
  "skipped_sessions": {
    "send_failed": 1
  },
  "project_issues": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "skipped": 1,
      "reason": "no active sign-in token for this account"
    }
  ]
}
`,
		},
		"discovery-blocked in window": {
			exitCode: 0,
			textStdout: "Sent: 0 session(s), 0 records, 0 B\n" +
				"Skipped segments: project_blocked:suspended=1\n",
			jsonStdout: `{
  "discovered_files": 1,
  "sent_sessions": 0,
  "sent_records": 0,
  "sent_bytes": 0,
  "skipped_segments": {
    "project_blocked:suspended": 1
  }
}
`,
		},
		"stored earlier failure": {
			exitCode: 0,
			textStdout: "Sent: 0 session(s), 0 records, 0 B\n" +
				"Skipped sessions: failed_previously=1\n" +
				"Failed sessions (1):\n" +
				"  - project-a claude:11111111-1111-1111-1111-111111111111 [previous run]: HTTP 400: bad payload\n" +
				"Run `terma history upload --retry-failed` to try failed sessions again.\n",
			jsonStdout: `{
  "discovered_files": 1,
  "sent_sessions": 0,
  "sent_records": 0,
  "sent_bytes": 0,
  "skipped_sessions": {
    "failed_previously": 1
  },
  "failed": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "source_system": "claude",
      "session_id": "11111111-1111-1111-1111-111111111111",
      "reason": "HTTP 400: bad payload",
      "rejected_records": 2,
      "previously": true,
      "failed_at": "2026-11-20T10:00:00Z"
    }
  ]
}
`,
		},
		"cancel during discovery walk": {
			wantErr:     context.Canceled,
			wantErrText: "discover claude history: context canceled",
			textStdout:  "Sent: 0 session(s), 0 records, 0 B\n",
			jsonStdout: `{
  "discovered_files": 0,
  "sent_sessions": 0,
  "sent_records": 0,
  "sent_bytes": 0
}
`,
		},
		"cancel during final segment git lookup": {
			exitCode: 0,
			textStdout: "Sent: 0 session(s), 0 records, 0 B\n" +
				"Skipped sessions: empty_after_filter=1\n",
			textStderr: "Checking project-a (1 session(s))...\n",
			jsonStdout: `{
  "discovered_files": 1,
  "sent_sessions": 0,
  "sent_records": 0,
  "sent_bytes": 0,
  "planned": [
    {
      "enrollment_id": "enr-a",
      "project_id": "project-a",
      "project_label": "project-a",
      "sessions": 1,
      "records": 3,
      "estimated_bytes": 0
    }
  ],
  "skipped_sessions": {
    "empty_after_filter": 1
  }
}
`,
		},
	}

	for _, tc := range allMainGoldenCases() {
		want, ok := goldens[tc.name]
		if !ok {
			t.Fatalf("missing golden for %q", tc.name)
		}
		for _, mode := range []string{"text", "json"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				env := newMainGoldenEnv(t)
				tc.setup(t, env)
				args := append([]string{"history", "upload"}, tc.args...)
				if mode == "json" {
					args = append(args, "-o", "json")
				}
				var (
					out, stderr string
					err         error
				)
				if tc.run != nil {
					out, stderr, err = tc.run(t, env, args)
				} else {
					out, stderr, err = termaRun{}.exec(t, args...)
				}
				switch {
				case want.wantErr != nil:
					if !errors.Is(err, want.wantErr) {
						t.Fatalf("err = %v, want errors.Is(_, %v)", err, want.wantErr)
					}
					if want.wantErrText != "" && err.Error() != want.wantErrText {
						t.Errorf("err.Error() = %q, want %q", err.Error(), want.wantErrText)
					}
					if _, coded := exitCodeOf(err); coded {
						t.Errorf("err = %v unexpectedly carried exitCode", err)
					}
				case want.exitCode != 0:
					if code, coded := exitCodeOf(err); !coded || code != want.exitCode {
						t.Fatalf("exit = %v, want exitWith(%d)\nstdout:\n%s\nstderr:\n%s", err, want.exitCode, out, stderr)
					}
				default:
					if err != nil {
						t.Fatalf("err = %v, want nil\nstdout:\n%s\nstderr:\n%s", err, out, stderr)
					}
				}
				wantOut, wantErrOut := want.textStdout, want.textStderr
				if mode == "json" {
					wantOut, wantErrOut = want.jsonStdout, want.jsonStderr
				}
				if got := normalizeGolden(out); got != wantOut {
					t.Errorf("%s stdout =\n%q\nwant:\n%q", mode, got, wantOut)
				}
				if got := normalizeGolden(stderr); got != wantErrOut {
					t.Errorf("%s stderr =\n%q\nwant:\n%q", mode, got, wantErrOut)
				}
			})
		}
	}
}

package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const contractUser = "00000000-0000-4000-8000-000000000001"

type replayCase struct {
	Name     string   `json:"name"`
	Args     []string `json:"args"`
	Lines    []string `json:"lines"`
	ExitCode int      `json:"exitCode"`
}

func replayCases(t *testing.T) []replayCase {
	t.Helper()
	return loadHistoryStreamContract(t).StreamCases
}

func rebindUser(t *testing.T, fx *historyFixture, user string) {
	t.Helper()
	st, _, err := routing.Load(fx.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	cred := storedSessionOf(&fakeAuth{srv: fx.srv}, user)
	if err := saveSignIn(fx.cfgDir, cred); err != nil {
		t.Fatal(err)
	}
	if _, err := routing.Replace(fx.stateDir, config.DefaultProfile, nil, cred.Account(), func(s *routing.State) error {
		s.Projects = st.Projects
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fx.account = cred.Account()
}

var replaySetups = map[string]func(t *testing.T, fx *historyFixture){
	"start_with_account_v1": func(t *testing.T, fx *historyFixture) {
		for _, p := range []string{fx.ccPath, fx.cxPath} {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	},
	"since_all_v1": func(t *testing.T, fx *historyFixture) {
		for _, p := range []string{fx.ccPath, fx.cxPath} {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	},
	"account_mismatch_error_exit_7":   func(*testing.T, *historyFixture) {},
	"harness_filtered_start_and_plan": writeFixedClaudeSession,
	"unknown_harness_error_exit_1":    func(*testing.T, *historyFixture) {},
}

func fixedLengthDir(t *testing.T, length int) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pad := length - len(base) - 1
	if pad < 1 {
		t.Fatalf("temp dir %q is too long for a %d-byte path", base, length)
	}
	dir := filepath.Join(base, strings.Repeat("r", pad))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeFixedClaudeSession(t *testing.T, fx *historyFixture) {
	t.Helper()
	repo := fixedLengthDir(t, 200)
	for _, args := range [][]string{{"init", "-q", "-b", "main", repo}, {"-C", repo, "remote", "add", "origin", "https://github.com/acme/repo-a.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	lines := strings.Join([]string{
		`{"type":"user","uuid":"u1","promptId":"p1","sessionId":"11111111-1111-1111-1111-111111111111","cwd":` + jsonQuote(repo) + `,"version":"2.1.301","timestamp":"2026-11-01T10:00:00Z","message":{"role":"user","content":"contract prompt"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"11111111-1111-1111-1111-111111111111","cwd":` + jsonQuote(repo) + `,"version":"2.1.301","timestamp":"2026-11-01T10:00:01Z","requestId":"req_contract_1","message":{"id":"msg_1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"contract reply"}],"usage":{"input_tokens":80,"output_tokens":20,"cache_read_input_tokens":10,"cache_creation_input_tokens":0}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fx.ccPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fx.ccPath, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryStreamContractCasesReplayAgainstTheCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the contract records the agents terma supports on macOS and Linux")
	}
	for _, c := range replayCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			setup, ok := replaySetups[c.Name]
			if !ok {
				t.Fatalf("contract case %q has no replay setup", c.Name)
			}
			if len(c.Args) == 0 {
				t.Fatalf("contract case %q has no args", c.Name)
			}
			fx := newHistoryFixture(t)
			rebindUser(t, fx, contractUser)
			setup(t, fx)
			out, _, err := termaRun{env: map[string]string{"TERMA_ENV": config.EnvDev}}.exec(t, c.Args...)
			code := 0
			if err != nil {
				var ok bool
				if code, ok = exitCodeOf(err); !ok {
					t.Fatalf("run ended without an exit code: %v\n%s", err, out)
				}
			}
			if code != c.ExitCode {
				t.Errorf("exit = %d, want %d", code, c.ExitCode)
			}
			var want bytes.Buffer
			for _, l := range c.Lines {
				want.WriteString(l + "\n")
			}
			if out != want.String() {
				t.Errorf("stdout differs from the contract case\n got:\n%s\nwant:\n%s", out, want.String())
			}
		})
	}
}

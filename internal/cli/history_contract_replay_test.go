package cli

import (
	"bytes"
	"os"
	"runtime"
	"testing"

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
	"account_mismatch_error_exit_7": func(*testing.T, *historyFixture) {},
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

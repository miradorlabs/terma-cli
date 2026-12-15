package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type historyStreamContract struct {
	HelpFlags   []string     `json:"helpFlags"`
	StreamCases []replayCase `json:"streamCases"`
}

func loadHistoryStreamContract(t *testing.T) historyStreamContract {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "history", "testdata", "history_stream_contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var raw struct {
		Comment []string `json:"$comment"`
		historyStreamContract
	}
	if err := dec.Decode(&raw); err != nil {
		t.Fatal(err)
	}
	c := raw.historyStreamContract
	if len(c.StreamCases) == 0 || len(c.HelpFlags) == 0 {
		t.Fatal("contract has no cases")
	}
	return c
}

func contractCase(t *testing.T, name string) []string {
	t.Helper()
	for _, c := range loadHistoryStreamContract(t).StreamCases {
		if c.Name == name {
			return c.Lines
		}
	}
	t.Fatalf("no contract case %q", name)
	return nil
}

func streamLineType(typ string) any {
	switch typ {
	case historyLineStart:
		return &historyStreamStart{}
	case historyLineDiscover:
		return &historyStreamDiscover{}
	case historyLineHoldings:
		return &historyStreamHoldings{}
	case historyLinePlan:
		return &historyStreamPlan{}
	case historyLineSessionStart, historyLineSessionDone, historyLineSessionFailed, historyLineSessionSkipped:
		return &historyStreamSession{}
	case historyLineProjectBlocked:
		return &historyStreamProjectBlocked{}
	case historyLineSummary:
		return &historyStreamSummary{}
	case historyLineError:
		return &historyStreamError{}
	}
	return nil
}

func TestHistoryStreamContractLinesMatchTheEncoder(t *testing.T) {
	for _, c := range loadHistoryStreamContract(t).StreamCases {
		t.Run(c.Name, func(t *testing.T) {
			for _, line := range c.Lines {
				var head struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal([]byte(line), &head); err != nil {
					t.Fatalf("not JSON: %q: %v", line, err)
				}
				v := streamLineType(head.Type)
				if v == nil {
					t.Fatalf("unknown line type %q", head.Type)
				}
				dec := json.NewDecoder(strings.NewReader(line))
				dec.DisallowUnknownFields()
				if err := dec.Decode(v); err != nil {
					t.Fatalf("%s line does not decode into the encoder's type: %v\n%s", head.Type, err, line)
				}
				got, err := encodeStreamLine(v)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != line+"\n" {
					t.Errorf("%s line re-encodes differently:\n got %s\nwant %s", head.Type, got, line)
				}
			}
		})
	}
}

func TestHistoryUploadHelpListsContractFlags(t *testing.T) {
	newHistoryFixture(t)
	out, _, err := termaRun{}.exec(t, "history", "upload", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range loadHistoryStreamContract(t).HelpFlags {
		if !strings.Contains(out, "  "+f+" ") {
			t.Errorf("--help does not list %s:\n%s", f, out)
		}
	}
}

func countHTTP(fx *historyFixture) *atomic.Int64 {
	var n atomic.Int64
	next := fx.srv.Config.Handler
	fx.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		next.ServeHTTP(w, r)
	})
	return &n
}

const contractOtherUser = "00000000-0000-4000-8000-000000000002"

func TestHistoryUploadExpectUserMismatchStopsBeforeAnyRequest(t *testing.T) {
	want := contractCase(t, "account_mismatch_error_exit_7")
	for _, mode := range [][]string{nil, {"--dry-run"}} {
		t.Run(strings.Join(append([]string{"stream"}, mode...), " "), func(t *testing.T) {
			fx := newHistoryFixture(t)
			calls := countHTTP(fx)
			args := append([]string{"history", "upload", "--json-stream", "--expect-user", contractOtherUser}, mode...)
			out, _, err := termaRun{env: map[string]string{"TERMA_ENV": config.EnvDev}}.exec(t, args...)
			if code, ok := exitCodeOf(err); !ok || code != ExitAccountMismatch {
				t.Fatalf("exit = %v, want %d\n%s", err, ExitAccountMismatch, out)
			}
			if out != strings.Join(want, "\n")+"\n" {
				t.Errorf("stdout:\n%s\nwant the contract's account_mismatch case:\n%s", out, want[0])
			}
			if n := calls.Load(); n != 0 {
				t.Errorf("made %d HTTP request(s) before refusing, want 0", n)
			}
			if _, err := os.Stat(filepath.Join(fx.stateDir, "history")); !os.IsNotExist(err) {
				t.Errorf("history state was touched before refusing: %v", err)
			}
		})
	}

	t.Run("text mode stops before any request with a plain error", func(t *testing.T) {
		fx := newHistoryFixture(t)
		calls := countHTTP(fx)
		_, _, err := termaRun{env: map[string]string{"TERMA_ENV": config.EnvDev}}.exec(t, "history", "upload", "--expect-user", contractOtherUser)
		if err == nil {
			t.Fatal("text mode did not fail on account mismatch")
		}
		if _, coded := exitCodeOf(err); coded {
			t.Errorf("text mode ended with an exit code of its own: %v", err)
		}
		if !strings.Contains(err.Error(), contractOtherUser) {
			t.Errorf("err = %q, want it to name %s", err.Error(), contractOtherUser)
		}
		if n := calls.Load(); n != 0 {
			t.Errorf("made %d HTTP request(s) before refusing, want 0", n)
		}
		if _, err := os.Stat(filepath.Join(fx.stateDir, "history")); !os.IsNotExist(err) {
			t.Errorf("history state was touched before refusing: %v", err)
		}
	})

	t.Run("sign-in from another environment is a mismatch", func(t *testing.T) {
		fx := newHistoryFixture(t)
		calls := countHTTP(fx)
		cred := storedSession(&fakeAuth{srv: fx.srv})
		cred.AuthURL = "https://other-auth.example.test"
		if err := saveSignIn(fx.cfgDir, cred); err != nil {
			t.Fatal(err)
		}
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--expect-user", cred.UserID)
		if code, ok := exitCodeOf(err); !ok || code != ExitAccountMismatch {
			t.Fatalf("exit = %v, want %d\n%s", err, ExitAccountMismatch, out)
		}
		if code, _ := lastError(t, out); code != historyErrAccountMismatch {
			t.Errorf("code = %q, want %q", code, historyErrAccountMismatch)
		}
		if n := calls.Load(); n != 0 {
			t.Errorf("made %d HTTP request(s), want 0", n)
		}
	})

	t.Run("project server-key sign-in is a mismatch", func(t *testing.T) {
		fx := newHistoryFixture(t)
		calls := countHTTP(fx)
		if err := auth.DeleteCredential(fx.cfgDir, config.DefaultProfile); err != nil {
			t.Fatal(err)
		}
		if err := keystore.Set(fx.cfgDir, "project-a", testServerKey, keystore.Hosts{}); err != nil {
			t.Fatal(err)
		}
		if err := config.UpdateProfile(fx.cfgDir, config.DefaultProfile, func(p *config.Profile) {
			p.ServerKeySignIn, p.ServerKeyAuthURL, p.Project, p.OrganizationID = true, fx.srv.URL, "project-a", "org-a"
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := routing.Replace(fx.stateDir, config.DefaultProfile, nil, sendas.NoPersonLane, func(*routing.State) error { return nil }); err != nil {
			t.Fatal(err)
		}
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--expect-user", "u-1")
		if code, ok := exitCodeOf(err); !ok || code != ExitAccountMismatch {
			t.Fatalf("exit = %v, want %d\n%s", err, ExitAccountMismatch, out)
		}
		if n := calls.Load(); n != 0 {
			t.Errorf("made %d HTTP request(s), want 0", n)
		}
	})

	t.Run("signed out stays signed_out", func(t *testing.T) {
		fx := newHistoryFixture(t)
		if err := auth.DeleteCredential(fx.cfgDir, config.DefaultProfile); err != nil {
			t.Fatal(err)
		}
		out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--expect-user", contractOtherUser)
		if code, ok := exitCodeOf(err); !ok || code != ExitSignedOut {
			t.Fatalf("exit = %v, want %d\n%s", err, ExitSignedOut, out)
		}
		if code, _ := lastError(t, out); code != historyErrSignedOut {
			t.Errorf("code = %q, want %q", code, historyErrSignedOut)
		}
	})

	for _, bad := range []string{"--expect-user=", "--expect-user=u 1"} {
		t.Run("usage error "+bad, func(t *testing.T) {
			newHistoryFixture(t)
			out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", bad)
			if code, ok := exitCodeOf(err); !ok || code != 1 {
				t.Fatalf("exit = %v, want 1\n%s", err, out)
			}
			if code, msg := lastError(t, out); code != historyErrFailed || !strings.Contains(msg, "--expect-user") {
				t.Errorf("error = (%q, %q), want failed naming --expect-user", code, msg)
			}
		})
	}
}

func TestHistoryUploadExpectUserMatchUploadsAndStartCarriesAccount(t *testing.T) {
	fx := newHistoryFixture(t)
	calls := countHTTP(fx)
	out, _, err := termaRun{env: map[string]string{"TERMA_ENV": config.EnvDev}}.exec(t, "history", "upload", "--json-stream", "--since", "30d", "--expect-user", "u-1")
	if err != nil {
		t.Fatalf("exit = %v\n%s", err, out)
	}
	lines := streamLines(t, out)
	if got := streamTypes(lines); !strings.HasPrefix(got, "start discover holdings") || !strings.HasSuffix(got, "summary") {
		t.Fatalf("lines = %q\n%s", got, out)
	}
	if calls.Load() == 0 {
		t.Error("a matching account made no requests")
	}

	start := lines[0]
	acct, ok := start["account"].(map[string]any)
	if !ok || acct["user_id"] != "u-1" || acct["env"] != config.EnvDev || len(acct) != 2 {
		t.Errorf("start.account = %v, want exactly {user_id: u-1, env: dev}", start["account"])
	}
	var pinned map[string]any
	if err := json.Unmarshal([]byte(contractCase(t, "start_with_account_v1")[0]), &pinned); err != nil {
		t.Fatal(err)
	}
	if got, want := sortedKeys(start), sortedKeys(pinned); !slices.Equal(got, want) {
		t.Errorf("start keys = %v, want the contract's %v", got, want)
	}
	if strings.Contains(out, "dev@example.com") || strings.Contains(out, "stored-u-1") {
		t.Errorf("stream carries an email or token:\n%s", out)
	}
}

func TestHistoryUploadStartCarriesAccountWithoutExpectUser(t *testing.T) {
	newHistoryFixture(t)
	out, _, err := termaRun{}.exec(t, "history", "upload", "--json-stream", "--dry-run")
	if err != nil {
		t.Fatalf("exit = %v\n%s", err, out)
	}
	acct, _ := streamLines(t, out)[0]["account"].(map[string]any)
	if acct["user_id"] != "u-1" || acct["env"] == "" {
		t.Errorf("start.account = %v, want the signed-in user and environment", acct)
	}
}

func TestStreamAccountLeavesOutASignInFromAnotherEnvironment(t *testing.T) {
	fx := newHistoryFixture(t)
	cfg := &config.Config{Dir: fx.cfgDir, ProfileName: config.DefaultProfile, AuthURL: "https://other-auth.example.test", Environment: config.EnvDev}
	if got := streamAccount(cfg, fx.account); got.UserID != "" || got.Env != config.EnvDev {
		t.Errorf("streamAccount = %+v, want no user id for a sign-in from another environment", got)
	}
	cfg.AuthURL = fx.srv.URL
	if got := streamAccount(cfg, fx.account); got.UserID != "u-1" {
		t.Errorf("streamAccount = %+v, want u-1", got)
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

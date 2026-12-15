package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

func TestBackgroundHistoryChecksTheOriginalHomeBeforeDiscovery(t *testing.T) {
	for _, harness := range []string{"codex", "claude"} {
		t.Run(harness, func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			caller, worker := t.TempDir(), t.TempDir()
			t.Setenv("CODEX_HOME", "")
			t.Setenv("T3CODE_HOME", "")
			t.Setenv("HOME", caller)
			t.Setenv("USERPROFILE", caller)
			if err := os.CopyFS(filepath.Join(worker, ".codex"), os.DirFS(fx.codexDir)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := (termaRun{}).exec(t, "history", "upload", "--background", "--harness", harness); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", worker)
			t.Setenv("USERPROFILE", worker)
			_, _, err := termaRun{}.exec(t, "history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", "1")
			if code, _ := exitCodeOf(err); code != ExitIncomplete || fx.holdingsCalls() != 0 || fx.receivedBy("project-a")+fx.receivedBy("project-b") != 0 {
				t.Fatalf("worker read the wrong home: error=%v lookups=%d", err, fx.holdingsCalls())
			}
			if got, _ := os.UserHomeDir(); got != worker {
				t.Errorf("worker changed credential home to %s", got)
			}
			st, err := testApp.historyBackfillStatus(t.Context())
			if err != nil || st.State != backfillmeta.StateCompleteWithIssues || st.Queued || st.LastError == "" {
				t.Errorf("unverifiable home should require a new request: %+v %v", st, err)
			}
			if err := applyDiscoveryJob(backfillmeta.Job{}, nil, nil); err == nil {
				t.Error("accepted a job without home information")
			}
		})
	}
}

func TestHistoryLosingSetupStopsBeforeTheNextRequest(t *testing.T) {
	for _, mode := range []string{"foreground", "supervised", "unreadable-job", "lookup-retry", "unreadable-job-retry"} {
		t.Run(mode, func(t *testing.T) {
			fx := newHistoryFixture(t)
			noBackfillRelay(t)
			path := filepath.Join(fx.stateDir, config.StateFormatFile)
			args := []string{"history", "upload", "--harness", "codex"}
			if mode != "foreground" {
				if _, _, err := (termaRun{}).exec(t, append(args, "--background")...); err != nil {
					t.Fatal(err)
				}
				args = []string{"history", "upload", "--background", "--supervised", "--expect-account", fx.account, "--job-gen", "1"}
			}
			if mode == "unreadable-job" || mode == "unreadable-job-retry" {
				root, err := backfillmeta.Root(fx.stateDir, fx.account, config.DefaultProfile)
				if err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(root, backfillmeta.JobFile)
			}
			fx.answer(func(f *historyFixture) {
				if mode == "lookup-retry" || mode == "unreadable-job-retry" {
					f.throttleHeld = 1
				}
				f.onHoldings = func(string) {
					if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
						t.Error(err)
					}
				}
			})
			_, _, err := termaRun{}.exec(t, args...)
			if mode == "foreground" {
				if !errors.Is(err, history.ErrSetupLost) {
					t.Errorf("lost setup error=%v", err)
				}
			} else if code, _ := exitCodeOf(err); code != ExitNotSetUp {
				t.Errorf("worker should report setup loss, got %v", err)
			}
			if fx.holdingsCalls() != 1 || fx.receivedBy("project-b") != 0 {
				t.Fatalf("after setup loss: lookups=%d uploads=%d", fx.holdingsCalls(), fx.receivedBy("project-b"))
			}
			if mode == "unreadable-job" || mode == "unreadable-job-retry" {
				st, ok, err := history.ReadBackfillStatus(t.Context(), fx.stateDir, fx.account, config.DefaultProfile)
				if err != nil || !ok || st.State != backfillmeta.StatePausedAuth {
					t.Fatalf("unreadable job: status=%+v err=%v", st, err)
				}
			}
		})
	}
}

func TestDiscoveryHomeAllowsOnlyEquivalentSeparators(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, saved := range []string{home, home + "/", home + "//"} {
		if err := applyDiscoveryJob(backfillmeta.Job{DiscoveryHome: saved}, nil, nil); err != nil {
			t.Errorf("refused same folder %q: %v", saved, err)
		}
	}
	for _, saved := range []string{"", home + "-other", home + "/link/.."} {
		if err := applyDiscoveryJob(backfillmeta.Job{DiscoveryHome: saved}, nil, nil); !errors.Is(err, errDiscoveryHome) {
			t.Errorf("accepted different or unverifiable home %q", saved)
		}
	}
}

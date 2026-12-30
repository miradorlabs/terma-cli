package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestParseFastHookArgs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		args      []string
		wantEvent string
		wantRest  []string
		wantOK    bool
	}{
		{
			name:      "plain git hook",
			args:      []string{"hook", "prepare-commit-msg", ".git/COMMIT_EDITMSG", "message"},
			wantEvent: "prepare-commit-msg",
			wantRest:  []string{".git/COMMIT_EDITMSG", "message"},
			wantOK:    true,
		},
		{
			name:      "user flag",
			args:      []string{"hook", "--user", "post-tool-use"},
			wantEvent: "post-tool-use",
			wantRest:  []string{},
			wantOK:    true,
		},
		{
			name:      "user flag true",
			args:      []string{"hook", "--user=true", "session-start"},
			wantEvent: "session-start",
			wantRest:  []string{},
			wantOK:    true,
		},
		{
			name:      "user flag false",
			args:      []string{"hook", "--user=false", "post-commit"},
			wantEvent: "post-commit",
			wantRest:  []string{},
			wantOK:    true,
		},
		{
			name:      "double dash before dash-prefixed event",
			args:      []string{"hook", "--user", "--", "-custom-event", "--arg"},
			wantEvent: "-custom-event",
			wantRest:  []string{"--arg"},
			wantOK:    true,
		},
		{
			name:      "double dash plain event",
			args:      []string{"hook", "--", "post-tool-use", "-v"},
			wantEvent: "post-tool-use",
			wantRest:  []string{"-v"},
			wantOK:    true,
		},
		{
			name:      "args starting with dash after event match SetInterspersed false",
			args:      []string{"hook", "post-tool-use", "-x", "--flag", "--help", "--user"},
			wantEvent: "post-tool-use",
			wantRest:  []string{"-x", "--flag", "--help", "--user"},
			wantOK:    true,
		},
		{
			name:   "help long flag falls back to Cobra",
			args:   []string{"hook", "--help"},
			wantOK: false,
		},
		{
			name:   "help short flag falls back to Cobra",
			args:   []string{"hook", "-h"},
			wantOK: false,
		},
		{
			name:   "user then help falls back to Cobra",
			args:   []string{"hook", "--user", "--help"},
			wantOK: false,
		},
		{
			name:   "global flag before hook falls back to Cobra",
			args:   []string{"--profile", "work", "hook", "post-tool-use"},
			wantOK: false,
		},
		{
			name:   "env flag before hook falls back to Cobra",
			args:   []string{"--env", "dev", "hook", "prepare-commit-msg", "MSG"},
			wantOK: false,
		},
		{
			name:   "unknown flag after hook falls back to Cobra",
			args:   []string{"hook", "--profile", "work", "post-tool-use"},
			wantOK: false,
		},
		{
			name:   "missing event falls back to Cobra",
			args:   []string{"hook"},
			wantOK: false,
		},
		{
			name:   "only user flag falls back to Cobra",
			args:   []string{"hook", "--user"},
			wantOK: false,
		},
		{
			name:   "only double dash falls back to Cobra",
			args:   []string{"hook", "--"},
			wantOK: false,
		},
		{
			name:   "non-hook command",
			args:   []string{"status"},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ev, rest, ok := parseFastHookArgs(tc.args)
			if ok != tc.wantOK || ev != tc.wantEvent || !slices.Equal(rest, tc.wantRest) {
				t.Fatalf("parseFastHookArgs(%q) = (%q, %q, %v); want (%q, %q, %v)",
					tc.args, ev, rest, ok, tc.wantEvent, tc.wantRest, tc.wantOK)
			}
			if !ok {
				return
			}
			var gotArgs []string
			cmd := &cobra.Command{
				Use:  "hook <event> [args...]",
				Args: cobra.MinimumNArgs(1),
				RunE: func(_ *cobra.Command, args []string) error {
					gotArgs = append([]string(nil), args...)
					return nil
				},
			}
			cmd.Flags().Bool("user", false, "")
			cmd.Flags().SetInterspersed(false)
			cmd.SetArgs(tc.args[1:])
			if err := cmd.Execute(); err != nil {
				t.Fatalf("cobra parity for %q: %v", tc.args, err)
			}
			wantCobra := append([]string{ev}, rest...)
			if !slices.Equal(gotArgs, wantCobra) {
				t.Fatalf("cobra parsed %q as %q, fast path got %q", tc.args, gotArgs, wantCobra)
			}
		})
	}
}

func TestExecuteFastHookSkipsAgentsForGitHooks(t *testing.T) {
	t.Setenv("TERMA_HOOKS", "0")
	for _, ev := range []string{"prepare-commit-msg", "commit-msg", "post-commit", "pre-push"} {
		called := 0
		app := New(func(string) *agents.Registry {
			called++
			return agents.New()
		}, "test")
		if code := app.executeFastHook(t.TempDir(), t.TempDir(), ev, nil); code != 0 {
			t.Fatalf("%s exit code = %d, want 0", ev, code)
		}
		if called != 0 {
			t.Fatalf("%s called agentsFor %d times, want 0", ev, called)
		}
	}

	called := 0
	app := New(func(string) *agents.Registry {
		called++
		return agents.New()
	}, "test")
	if code := app.executeFastHook(t.TempDir(), t.TempDir(), "post-tool-use", nil); code != 0 {
		t.Fatalf("post-tool-use exit code = %d, want 0", code)
	}
	if called != 1 {
		t.Fatalf("post-tool-use called agentsFor %d times, want 1", called)
	}
}

func TestAppBinaryInfoIsLazyAndPreservesPreset(t *testing.T) {
	t.Parallel()
	app := New(func(string) *agents.Registry { return agents.New() }, "test")
	if app.binary != nil || app.binaryRead {
		t.Fatalf("New populated binary eagerly: binary=%v read=%v", app.binary, app.binaryRead)
	}
	info := app.binaryInfo()
	if info == nil || !app.binaryRead {
		t.Fatalf("binaryInfo() = %v (read=%v), want non-nil cached FileInfo", info, app.binaryRead)
	}
	if app.binaryInfo() != info {
		t.Fatal("second binaryInfo() did not reuse cached FileInfo")
	}

	tmp := filepath.Join(t.TempDir(), "sentinel")
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	preset, err := os.Stat(tmp)
	if err != nil {
		t.Fatal(err)
	}
	app2 := New(func(string) *agents.Registry { return agents.New() }, "test")
	app2.binary = preset
	if got := app2.binaryInfo(); got != preset {
		t.Fatalf("binaryInfo() overwrote preset binary: got %v, want %v", got, preset)
	}
}

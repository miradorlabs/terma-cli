//go:build unix

package doctor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
)

type fakeStatusLiner struct {
	agentstest.Agent
	st agents.StatusLineState
}

func (fakeStatusLiner) InstallStatusLine() (bool, error) { return false, nil }

func (f fakeStatusLiner) StatusLineState(string) (agents.StatusLineState, error) { return f.st, nil }

func (fakeStatusLiner) RemoveStatusLine() (bool, error) { return false, nil }

func (f fakeStatusLiner) DeclarativeConfig(agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	return agents.DeclarativeConfig{Agent: f.ID, Files: []agents.DeclarativeFile{{Target: "~/.decl/" + filepath.Base(f.st.ConfigPath), Format: "json"}}}, nil
}

func statusLinePaths(t *testing.T) map[string]string {
	t.Helper()
	plain := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(plain, []byte(`{}`), 0o444); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"read-only file": plain, "symlink into a read-only directory": lockedDirLink(t)}
}

func TestJudgeStatusLineReadOnly(t *testing.T) {
	t.Parallel()
	for name, path := range statusLinePaths(t) {
		for _, tc := range []struct {
			capture StatusLineCapture
			st      agents.StatusLineState
			agent   string
			fix     []string
		}{
			{StatusLineNotWrapped, agents.StatusLineState{}, "decl", []string{"`terma setup --print-config --harness decl` prints it", "(or its directory) writable"}},
			{StatusLineReplaced, agents.StatusLineState{Replaced: true}, "decl", []string{"`terma setup --print-config --harness decl` prints it", "(or its directory) writable"}},
			{StatusLineSwitchedOff, agents.StatusLineState{Disabled: true}, "", []string{`remove "enabled": false (or set "enabled": true) in your config manager`, "(or its directory) writable"}},
		} {
			tc.st.ConfigPath = path
			v := JudgeStatusLine(fakeStatusLiner{agentstest.Agent{ID: "decl"}, tc.st}, "")
			if v.Capture != tc.capture || !v.ReadOnly || v.Agent != tc.agent {
				t.Fatalf("%s %v: verdict %+v", name, tc.capture, v)
			}
			c := StatusLineCheck(v)
			if c.Status != Warn || c.Fix == "terma setup" {
				t.Fatalf("%s %v: check %+v", name, tc.capture, c)
			}
			wantIn(t, name+" detail", c.Detail, "read-only")
			wantIn(t, name+" fix", c.Fix, tc.fix...)
			if tc.capture == StatusLineSwitchedOff {
				wantNotIn(t, name+" fix", c.Fix, "--print-config")
			}
		}
		v := JudgeStatusLine(fakeStatusLiner{agentstest.Agent{ID: "decl"}, agents.StatusLineState{ConfigPath: path, Installed: true}}, "")
		if v.Capture != StatusLineDefault || v.ReadOnly {
			t.Fatalf("%s wrapped: %+v", name, v)
		}
		if c := StatusLineCheck(v); c.Status != Pass || c.Fix != "" {
			t.Fatalf("%s wrapped: %+v", name, c)
		}
	}
}

func TestJudgeStatusLineWritableStillRunsSetup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	v := JudgeStatusLine(fakeStatusLiner{agentstest.Agent{ID: "decl"}, agents.StatusLineState{ConfigPath: path}}, "")
	if v.ReadOnly || v.Agent != "" {
		t.Fatalf("writable: %+v", v)
	}
	if c := StatusLineCheck(v); c.Status != Warn || c.Fix != "terma setup" {
		t.Fatalf("writable: %+v", c)
	}
}

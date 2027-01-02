//go:build unix

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/repohooks"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type agentRepo struct {
	t         *testing.T
	bin, root string
	edits     int
}

func newAgentRepo(t *testing.T) *agentRepo {
	t.Helper()
	bin := termaBinary(t)
	configDir, stateDir := t.TempDir(), t.TempDir()
	useDirs(t, configDir, stateDir)
	t.Setenv("TERMA_CONFIG_DIR", configDir)
	t.Setenv("TERMA_STATE_DIR", stateDir)
	t.Setenv("TERMA_HOOKS", "")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitOut(t, root, "init", "-q", "-b", "main")
	gitOut(t, root, "config", "user.email", "dev@example.com")
	gitOut(t, root, "config", "user.name", "Dev")
	gitOut(t, root, "remote", "add", "origin", "git@github.com:acme/"+filepath.Base(root)+".git")
	gitOut(t, root, "commit", "-q", "--allow-empty", "-m", "init")
	admitHere(t, root, "project-editor")
	signInHereAs(t, "u-editor")
	hookruntest.RelayOn(t, stateDir)
	noRelay := filepath.Join(claim.Dir(stateDir), daemon.ErrorFile)
	if err := os.WriteFile(noRelay, []byte("not in this test"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := repohooks.Install(stateDir, bin, filepath.Join(root, ".git")); err != nil {
		t.Fatal(err)
	}
	return &agentRepo{t: t, bin: bin, root: root}
}

func (r *agentRepo) edit() {
	r.t.Helper()
	r.edits++
	path := filepath.Join(r.root, "agent.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("line\n", r.edits)), 0o644); err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(r.bin, "hook", "post-tool-use")
	cmd.Dir = r.root
	cmd.Stdin = strings.NewReader(`{"session_id":"sess-editor","cwd":"` + r.root + `","hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"` + path + `"}}`)
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("post-tool-use: %v\n%s", err, out)
	}
	gitOut(r.t, r.root, "add", "agent.txt")
}

func (r *agentRepo) commit(editor string, args ...string) (message string, committed bool) {
	r.t.Helper()
	before := gitOut(r.t, r.root, "rev-parse", "HEAD")
	cmd := exec.Command("git", args...)
	cmd.Dir = r.root
	cmd.Env = append(os.Environ(), "GIT_EDITOR="+editor)
	out, err := cmd.CombinedOutput()
	committed = gitOut(r.t, r.root, "rev-parse", "HEAD") != before
	if committed != (err == nil) {
		r.t.Fatalf("git %v: %v, yet committed = %v\n%s", args, err, committed, out)
	}
	return gitOut(r.t, r.root, "log", "-1", "--format=%B"), committed
}

func writes(message string) string {
	return `f() { { printf '` + message + `\n'; cat "$1"; } > "$1.new" && mv "$1.new" "$1"; }; f`
}

func TestCommitsWrittenInTheEditor(t *testing.T) {
	r := newAgentRepo(t)
	write := func(name, body string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	hints := write("hints", "# Say why, not what\n")
	form := write("form", "Ticket: none\n")
	message := write("message", "from a file\n")

	const closed = "true"
	for _, tc := range []struct {
		what    string
		editor  string
		args    []string
		aborted bool
		want    string
		plain   bool
		config  []string
	}{
		{what: "closed without a message", editor: closed, args: []string{"commit"}, aborted: true},
		{what: "closed without a message, showing the diff", editor: closed, args: []string{"commit", "-v"}, aborted: true},
		{what: "closed without a message, signing off", editor: closed, args: []string{"commit", "-s"}, aborted: true},
		{what: "closed on a template of comments", editor: closed, args: []string{"-c", "commit.template=" + hints, "commit"}, aborted: true},
		{what: "closed on a template to fill in", editor: closed, args: []string{"commit", "-t", form}, aborted: true},
		{what: "emptied", editor: "f() { : > \"$1\"; }; f", args: []string{"commit"}, aborted: true},
		{what: "left with the editor failing", editor: "false", args: []string{"commit"}, aborted: true},
		{what: "an empty -m", editor: closed, args: []string{"commit", "-m", ""}, aborted: true},
		{what: "closed, scissors cleanup", editor: closed, args: []string{"commit", "--cleanup=scissors"}, aborted: true},

		{what: "written", editor: writes("subject"), args: []string{"commit"}, want: "subject"},
		{what: "written above the diff", editor: writes("subject"), args: []string{"commit", "-v"}, want: "subject"},
		{what: "written and signed off", editor: writes("subject"), args: []string{"commit", "-s"}, want: "subject"},
		{what: "written over a template of comments", editor: writes("subject"), args: []string{"-c", "commit.template=" + hints, "commit"}, want: "subject"},
		{what: "a template filled in", editor: writes("subject"), args: []string{"commit", "-t", form}, want: "subject"},
		{what: "written, scissors cleanup", editor: writes("subject"), args: []string{"commit", "--cleanup=scissors"}, want: "subject"},
		{what: "written, whitespace cleanup", editor: writes("subject"), args: []string{"commit", "--cleanup=whitespace"}, want: "subject"},
		{what: "written, verbatim cleanup", editor: writes("subject"), args: []string{"commit", "--cleanup=verbatim"}, want: "subject"},
		{what: "-m", editor: closed, args: []string{"commit", "-m", "given"}, want: "given"},
		{what: "-m past the hooks that may refuse", editor: closed, args: []string{"commit", "--no-verify", "-m", "given"}, want: "given"},
		{what: "-m opening with an issue number", editor: closed, args: []string{"commit", "-m", "#123 fix parsing"}, want: "#123 fix parsing\n\nAgent-Session-Id: "},
		{what: "-m of comments only, strip cleanup", editor: closed, args: []string{"commit", "-m", "# nothing said"}, aborted: true, config: []string{"commit.cleanup", "strip"}},
		{what: "-F", editor: closed, args: []string{"commit", "-F", message}, want: "from a file"},
		{what: "a fixup", editor: closed, args: []string{"commit", "--fixup", "HEAD"}, want: "fixup! "},
		{what: "an amend keeping the message", editor: closed, args: []string{"commit", "--amend"}, want: "fixup! "},
		{what: "an amend reworded in the editor", editor: writes("reworded"), args: []string{"commit", "--amend"}, want: "reworded"},
		{what: "written past the hooks that may refuse", editor: writes("subject"), args: []string{"commit", "--no-verify"}, want: "subject", plain: true},
		{what: "written with an issue number, whitespace cleanup", editor: writes("#123 fix"), args: []string{"commit"}, want: "#123 fix", config: []string{"commit.cleanup", "whitespace"}},
		{what: "written with an issue number, verbatim cleanup", editor: writes("#123 fix"), args: []string{"commit", "-v"}, want: "#123 fix", config: []string{"commit.cleanup", "verbatim"}},
		{what: "written with an issue number, scissors cleanup", editor: writes("#123 fix"), args: []string{"commit"}, want: "#123 fix", config: []string{"commit.cleanup", "scissors"}},
		{what: "closed without a message, scissors configured", editor: closed, args: []string{"commit"}, aborted: true, config: []string{"commit.cleanup", "scissors"}},
		{what: "an issue number above a template, scissors cleanup", editor: writes("#123 fix"), args: []string{"commit", "-t", form}, want: "#123 fix", config: []string{"commit.cleanup", "scissors"}},
		{what: "a template without its hints under another comment character", editor: `f() { grep -v "^;" "$1" > "$1.new"; mv "$1.new" "$1"; }; f`, args: []string{"-c", "core.commentChar=;", "commit", "-t", form}, aborted: true},
		{what: "a template left as it is, git -c commit.cleanup=scissors", editor: closed, args: []string{"-c", "commit.cleanup=scissors", "commit", "-t", form}, aborted: true},
		{what: "an issue number, git -c commit.cleanup=scissors", editor: writes("#123 fix"), args: []string{"-c", "commit.cleanup=scissors", "commit"}, want: "#123 fix"},
		{what: "-m after a draft was left behind", editor: closed, args: []string{"commit", "-m", "given"}, want: "given"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			r.t = t
			r.edit()
			if tc.config != nil {
				gitOut(t, r.root, "config", tc.config[0], tc.config[1])
				defer gitOut(t, r.root, "config", "--unset", tc.config[0])
			}
			got, committed := r.commit(tc.editor, tc.args...)
			if committed == tc.aborted {
				t.Fatalf("committed = %v; the last message is\n%s", committed, got)
			}
			if tc.aborted {
				return
			}
			want := 1
			if tc.plain {
				want = 0
			}
			if n := strings.Count(got, "Agent-Session-Id: sess-editor"); n != want || !strings.HasPrefix(got, tc.want) {
				t.Fatalf("%d session trailers, want %d, under %q:\n%s", n, want, tc.want, got)
			}
		})
	}
}

func TestEditorCommitsUnderAnotherCommentCharacter(t *testing.T) {
	r := newAgentRepo(t)
	gitOut(t, r.root, "config", "core.commentChar", ";")
	r.edit()
	if got, committed := r.commit("true", "commit"); committed {
		t.Fatalf("closing the editor committed:\n%s", got)
	}
	got, committed := r.commit(writes("# a heading"), "commit")
	if !committed || strings.Count(got, "Agent-Session-Id: sess-editor") != 1 || !strings.HasPrefix(got, "# a heading") {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
}

func TestAnEditorCommitWithoutTheCommitMsgHookIsStillStamped(t *testing.T) {
	r := newAgentRepo(t)
	r.edit()
	if err := os.Remove(filepath.Join(r.root, ".git", "hooks", "commit-msg")); err != nil {
		t.Fatal(err)
	}
	got, committed := r.commit(writes("subject"), "commit")
	if !committed || strings.Count(got, "Agent-Session-Id: sess-editor") != 1 {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
	r.edit()
	if _, err := os.Stat(filepath.Join(r.root, ".git", "hooks", "commit-msg")); err != nil {
		t.Fatalf("the next session hook did not install it: %v", err)
	}
}

func TestADraftNeverStampsAMerge(t *testing.T) {
	r := newAgentRepo(t)
	gitOut(t, r.root, "checkout", "-q", "-b", "side")
	r.edit()
	r.commit("true", "commit", "-m", "side")
	gitOut(t, r.root, "checkout", "-q", "main")
	r.edit()
	if got, committed := r.commit("false", "commit"); committed {
		t.Fatalf("an editor that failed committed:\n%s", got)
	}
	if _, err := os.Stat(repohooks.DraftPath(filepath.Join(r.root, ".git"))); err != nil {
		t.Fatalf("no draft was left behind, so this proves nothing: %v", err)
	}
	gitOut(t, r.root, "reset", "-q", "--hard")
	gitOut(t, r.root, "merge", "-q", "--no-commit", "--no-ff", "side")
	r.edit()
	if got, committed := r.commit(writes("merged"), "commit"); !committed || strings.Contains(got, "Agent-Session-Id") {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
}

func TestAnAmendWithNoEditorStampsAMessageOpeningWithAnIssueNumber(t *testing.T) {
	r := newAgentRepo(t)
	gitOut(t, r.root, "-c", "core.hooksPath=/dev/null", "commit", "-q", "--allow-empty", "-m", "#124 by hand")
	r.edit()
	got, committed := r.commit("true", "commit", "--amend", "--no-edit")
	if !committed || !strings.HasPrefix(got, "#124 by hand\n\nAgent-Session-Id: sess-editor") {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
}

func TestAnEditorClosedWithoutAMessageAbortsUnderAnyCommentChar(t *testing.T) {
	r := newAgentRepo(t)
	r.edit()
	if got, committed := r.commit("true", "-c", "core.commentChar=;", "commit"); committed {
		t.Fatalf("closing the editor made a commit:\n%s", got)
	}
	if got, committed := r.commit(`f() { sed 2d "$1" > "$1.new" && mv "$1.new" "$1"; }; f`, "-c", "core.commentChar=;", "commit"); committed {
		t.Fatalf("editing git's hints alone made a commit:\n%s", got)
	}
	got, committed := r.commit(writes("subject"), "-c", "core.commentChar=;", "commit")
	if !committed || !strings.HasPrefix(got, "subject\n") || !strings.Contains(got, "Agent-Session-Id: sess-editor") {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
}

func TestAnEditorClosedOnASubjectTheRepositoryFillsInKeepsTheStamp(t *testing.T) {
	r := newAgentRepo(t)
	own := filepath.Join(r.root, ".git", "hooks", "prepare-commit-msg.pre-terma")
	if err := os.WriteFile(own, []byte("#!/bin/sh\n{ echo 'ABC-1 from the branch'; cat \"$1\"; } > \"$1.new\" && mv \"$1.new\" \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.edit()
	if got, committed := r.commit("true", "commit"); !committed || !strings.HasPrefix(got, "ABC-1 from the branch\n\nAgent-Session-Id: sess-editor") {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
}

func TestAnEditorClosedWithoutAMessageAbortsWhenNoDraftCanBeKept(t *testing.T) {
	r := newAgentRepo(t)
	r.edit()
	dir := filepath.Dir(repohooks.DraftPath(filepath.Join(r.root, ".git")))
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if got, committed := r.commit("true", "commit"); committed {
		t.Fatalf("closing the editor made a commit:\n%s", got)
	}
}

func TestACallersEditorThatDoesNothingKeepsTheStamp(t *testing.T) {
	for _, args := range [][]string{{"commit", "--amend"}, {"commit", "--amend", "-v"}} {
		r := newAgentRepo(t)
		gitOut(t, r.root, "-c", "core.hooksPath=/dev/null", "commit", "-q", "--allow-empty", "-m", "by hand\n\nTicket-Id: A-1")
		r.edit()
		got, committed := r.commit(":", args...)
		if !committed || !strings.HasPrefix(got, "by hand\n\nTicket-Id: A-1\nAgent-Session-Id: sess-editor") {
			t.Fatalf("%v: committed = %v:\n%s", args, committed, got)
		}
	}
}

func TestACommitKeepingAScissorsLineIsReported(t *testing.T) {
	r := newAgentRepo(t)
	message := filepath.Join(t.TempDir(), "message")
	if err := os.WriteFile(message, []byte("subject\n\n# ------------------------ >8 ------------------------\nkept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.edit()
	if got, committed := r.commit("true", "commit", "-F", message); !committed || !strings.Contains(got, "subject\n\nAgent-Session-Id: sess-editor") || !strings.HasSuffix(strings.TrimSpace(got), "kept") {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
	data, err := os.ReadFile(filepath.Join(testApp.stateDir, spool.Dir, spool.EventsFile))
	if err != nil || strings.Contains(string(data), semconv.TermaCommitUnattributedEvent) {
		t.Fatalf("the stamped commit was reported as nobody's (%v):\n%s", err, data)
	}
}

func TestAnEditMadeWhileTheEditorIsOpenBelongsToTheNextCommit(t *testing.T) {
	r := newAgentRepo(t)
	r.edit()
	path := filepath.Join(r.root, "agent.txt")
	hook := `printf '%s' '{"session_id":"sess-later","cwd":"` + r.root + `","hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"` + path + `"}}' | '` + r.bin + `' hook post-tool-use`
	editor := `f() { echo later >> '` + path + `'; ` + hook + `; printf 'first\n' > "$1"; }; f`
	got, committed := r.commit(editor, "commit")
	if !committed || strings.Contains(got, "sess-later") || strings.Count(got, "Agent-Session-Id: sess-editor") != 1 {
		t.Fatalf("committed = %v; the first commit is credited to\n%s", committed, got)
	}
	gitOut(t, r.root, "add", "agent.txt")
	got, committed = r.commit("true", "commit", "-m", "second")
	if !committed || strings.Count(got, "Agent-Session-Id: sess-later") != 1 {
		t.Fatalf("committed = %v; the second commit lost its session:\n%s", committed, got)
	}
}

func TestTheRepositorysOwnCommitMsgHookKeepsItsSay(t *testing.T) {
	r := newAgentRepo(t)
	own := filepath.Join(r.root, ".git", "hooks", "commit-msg.pre-terma")
	if err := os.WriteFile(own, []byte("#!/bin/sh\ngrep -q ABC- \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.edit()
	if got, committed := r.commit(writes("no ticket"), "commit"); committed {
		t.Fatalf("its refusal was lost:\n%s", got)
	}
	got, committed := r.commit(writes("ABC-1 ticket"), "commit")
	if !committed || strings.Count(got, "Agent-Session-Id: sess-editor") != 1 {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
}

func TestTheRepositorysSubjectAboveATemplateIsStamped(t *testing.T) {
	r := newAgentRepo(t)
	form := filepath.Join(t.TempDir(), "form")
	if err := os.WriteFile(form, []byte("Ticket: none\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, r.root, "config", "commit.template", form)
	own := filepath.Join(r.root, ".git", "hooks", "prepare-commit-msg.pre-terma")
	write := func(body string) {
		if err := os.WriteFile(own, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(`{ echo 'ABC-1 from the branch'; cat "$1"; } > "$1.new" && mv "$1.new" "$1"`)
	r.edit()
	if got, committed := r.commit("true", "commit"); !committed || !strings.HasPrefix(got, "ABC-1 from the branch\nTicket: none\n\nAgent-Session-Id: sess-editor") {
		t.Fatalf("committed = %v:\n%s", committed, got)
	}
	gitOut(t, r.root, "config", "--unset", "commit.template")
	r.edit()
	if got, committed := r.commit("true", "-c", "commit.template="+form, "commit"); !committed || !strings.Contains(got, "Agent-Session-Id: sess-editor") {
		t.Fatalf("a template from the command line: committed = %v:\n%s", committed, got)
	}
	gitOut(t, r.root, "config", "commit.template", form)
	write("exit 0")
	r.edit()
	if got, committed := r.commit("true", "commit"); committed {
		t.Fatalf("an untouched template made a commit:\n%s", got)
	}
}

func TestEditorCommitsWhenGitPicksTheCommentCharacter(t *testing.T) {
	r := newAgentRepo(t)
	gitOut(t, r.root, "config", "core.commentChar", "auto")
	form := filepath.Join(t.TempDir(), "form")
	if err := os.WriteFile(form, []byte("# Heading\nplaceholder\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	onlyHints := `f() { grep '^;' "$1" > "$1.new"; [ -s "$1.new" ] || exit 1; mv "$1.new" "$1"; }; f`
	for _, args := range [][]string{{"commit", "-t", form}, {"commit", "-v", "-t", form}} {
		r.edit()
		if got, committed := r.commit(onlyHints, args...); committed {
			t.Fatalf("%v: git's hints alone made a commit:\n%s", args, got)
		}
		if got, committed := r.commit("true", args...); committed {
			t.Fatalf("%v: an untouched template made a commit:\n%s", args, got)
		}
		got, committed := r.commit(writes("# subject"), args...)
		if !committed || !strings.HasPrefix(got, "# subject\n# Heading\nplaceholder\n\nAgent-Session-Id: sess-editor") {
			t.Fatalf("%v: committed = %v:\n%s", args, committed, got)
		}
	}
}

func TestAnAmendIsStampedAboveTheDiffWhateverTheCommentCharacter(t *testing.T) {
	r := newAgentRepo(t)
	gitOut(t, r.root, "commit", "--no-verify", "--allow-empty", "-m", "first")
	for _, char := range []string{";", "/"} {
		gitOut(t, r.root, "commit", "--no-verify", "--allow-empty", "-m", "first")
		r.edit()
		if got, committed := r.commit(":", "-c", "core.commentChar="+char, "commit", "--amend", "-v"); !committed || !strings.HasPrefix(got, "first\n\nAgent-Session-Id: sess-editor") {
			t.Fatalf("%s: committed = %v:\n%s", char, committed, got)
		}
	}
}

func TestAnAbandonedCommitLeavesNoCopyOfTheDiff(t *testing.T) {
	r := newAgentRepo(t)
	form := filepath.Join(t.TempDir(), "form")
	if err := os.WriteFile(form, []byte("Ticket: none\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, char := range []string{"#", "/", "auto"} {
		gitOut(t, r.root, "config", "core.commentChar", char)
		r.edit()
		if got, committed := r.commit("false", "commit", "-v", "-t", form); committed {
			t.Fatalf("%s: committed:\n%s", char, got)
		}
		data, err := os.ReadFile(repohooks.DraftPath(filepath.Join(r.root, ".git")))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "Ticket: none") || strings.Contains(string(data), "+line") {
			t.Errorf("%s: the draft holds the diff, or not the template:\n%s", char, data)
		}
	}
}

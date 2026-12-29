package coach

import (
	"strings"
	"testing"
)

func TestSubcommandAfter(t *testing.T) {
	cases := []struct {
		cmd  string
		subs []string
		want bool
	}{
		{"/opt/homebrew/bin/tool run --agent plan hi", []string{"run"}, true},
		{"/opt/homebrew/bin/tool", []string{"run"}, false},
		{"node /usr/local/bin/tool exec -m m hi", []string{"exec", "e"}, true},
		{"/bin/zsh -c run", []string{"run"}, false},
	}
	for _, c := range cases {
		if got := SubcommandAfter(strings.Fields(c.cmd), "tool", c.subs...); got != c.want {
			t.Errorf("%q: got %v want %v", c.cmd, got, c.want)
		}
	}
}

func TestAncestorRunsStopsAtInit(t *testing.T) {
	prev := parentCommand
	parentCommand = func(int) (int, string) { return 1, "tool run" }
	defer func() { parentCommand = prev }()
	if !AncestorRuns(func(a []string) bool { return SubcommandAfter(a, "tool", "run") }) {
		t.Fatal("expected a headless ancestor")
	}
}

func TestAPersonIsPresentOnlyWhenTheCommandLinesSaySo(t *testing.T) {
	saved := parentCommand
	t.Cleanup(func() { parentCommand = saved })
	exec := func(args []string) bool { return SubcommandAfter(args, "codex", "exec") }
	override := func(string) string { return "1" }
	for _, c := range []struct {
		command string
		getenv  func(string) string
		want    bool
	}{
		{"codex", nil, true},
		{"codex exec hi", nil, false},
		{"", nil, false},
		{"", override, true},
	} {
		parentCommand = func(int) (int, string) { return 1, c.command }
		if got := PersonPresent(c.getenv, exec); got != c.want {
			t.Errorf("%q: present %v, want %v", c.command, got, c.want)
		}
	}
}

func TestHeadlessOverride(t *testing.T) {
	saved := parentCommand
	t.Cleanup(func() { parentCommand = saved })
	parentCommand = func(int) (int, string) { return 2, "codex exec hi" }
	match := func(args []string) bool { return SubcommandAfter(args, "codex", "exec") }
	if !Headless(func(string) string { return "" }, match) {
		t.Fatal("codex exec without the override should be headless")
	}
	if Headless(func(k string) string {
		if k == HeadlessEnv {
			return "1"
		}
		return ""
	}, match) {
		t.Fatal("the override should allow coaching a headless run")
	}
}

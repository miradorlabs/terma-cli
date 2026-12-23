package refdiff

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPerRunValuesAreNotChanges(t *testing.T) {
	roots := func(day string) string {
		return " The writable roots are `<codex-home>/visualizations/2026/12/" + day + "/<uuid>`, `<home>/Documents/Codex`, `<home>/Documents/Codex/<date>/say-hello-terma-profile`, `/private/tmp`, `<tmp>`."
	}
	snap := func(v, day, date, paste, shell, pid, tmp string) *Snapshot {
		run := "/bin/bash -c source <claude-config>/shell-snapshots/snapshot-bash-" + shell + ".sh 2>/dev/null"
		return &Snapshot{Harness: "codex-desktop", Version: v,
			Prompt: map[string]any{
				"system": []any{map[string]any{"text": roots(day)}, map[string]any{"text": "Env:\n  Today's date: " + date}},
				"context": []any{map[string]any{"text": "<filesystem><root><codex-home>/visualizations/2026/12/" + day + "/<uuid></root></filesystem>" + strings.Repeat("x", 200)},
					map[string]any{"text": "<pasted_content id=\"" + paste + "\">\nhi\n</pasted_content id=\"" + paste + "\">"}},
			},
			CLI: map[string]any{
				"launch": map[string]any{"env_values": map[string]any{
					"BAGGAGE": "sentry-environment=production,sentry-release=Claude%40" + v + ",sentry-public_key=<hex>,sentry-trace_id=<hex>,sentry-org_id=1158394",
					"BINDING": `[{"plugin_id":"codex-app-tools@openai-bundled","server_name":"codex_app","id":"app-tools-v1","path":"<tmp><uuid>.sock.mcp","pid":` + pid + `}]`}},
				"help": map[string]any{"acp --help": "Options:\n  --cwd  working directory\n      [default: \"<tmp>\n      " + tmp + "\"]"},
			},
			Filesystem: map[string]any{"linux/amd64": map[string]any{"tracer": "strace", "exec": map[string]any{
				run: map[string]any{"argv": []any{"/bin/bash", "-c", run}, "phases": []any{"turn"}}}}},
		}
	}
	a := snap("5.11492.0", "17", "Fri Nov 13 2026", "83e2", "rohfbrbkxcor", "2608", "ressv1.19.52028492095/010")
	b := snap("5.11492.2", "18", "Wed Nov 18 2026", "7da7", "vsmlfvvwwkbi", "2619", "ressv1.19.61008169649/008")
	for _, c := range New(a, b, nil, time.Now()).Changes {
		t.Errorf("a value of the run told as a change: %s", c.Title)
	}
}

func TestSteadyKeepsWhatTheBuildSays(t *testing.T) {
	for _, s := range []string{
		"See https://example.com/blog/2026/09/18/release for more.",
		"snapshot-bash-<n>-<id>.sh", "and 169 more (truncated for prompt size)",
		"Defaults to 10000 ms.", "May 2026", "sentry-environment=production",
	} {
		if got := Steady(s); got != s {
			t.Errorf("Steady(%q) = %q", s, got)
		}
	}
}

func TestStatsCountWhatChanged(t *testing.T) {
	filler := strings.Repeat("Some guidance that stays. ", 3)
	for _, c := range []struct{ name, a, b, note string }{
		{"one word", filler + "for allowed servers", filler + "for blocked servers", " (7 chars replaced)"},
		{"a number", filler + "Defaults to 10000 ms.", filler + "Defaults to 30000 ms.", " (5 chars replaced)"},
		{"one character", "v1 of it", "v2 of it", " (2 chars replaced)"},
		{"one sign", "a + b", "a - b", " (1 char replaced)"},
		{"an insertion", filler + "a script", filler + "a long script", " (+4 −0 chars)"},
		{"characters, not bytes", "a — b\nc", "a — b — d\nc", " (+2 −0 chars)"},
		{"realigned column", "  list               List servers", "  list [options]     List servers", " (+9 −0 chars)"},
		{"moved lines", "--a one\n--b two\n--c three", "--c three\n--a one\n--b two", " (order or spacing only)"},
		{"blank line", "--a one\n--b two", "--a one\n\n--b two", " (order or spacing only)"},
		{"moved and edited", "--a one\n--b two\n--c three\n--d four", "--d four\n--a one\n--b twenty\n--c three", " (+6 −3 chars)"},
	} {
		d, stats := unifiedDiff(c.a, c.b)
		if d == "" {
			t.Errorf("%s: no diff", c.name)
		}
		if got := stats.Note(); got != c.note {
			t.Errorf("%s: %q, want %q", c.name, got, c.note)
		}
	}
}

func TestLaunchValueTitle(t *testing.T) {
	env := func(v string) *Snapshot {
		return &Snapshot{Harness: "claude-desktop", Version: v, CLI: map[string]any{"launch": map[string]any{
			"env_values": map[string]any{"FLAGS": strings.Repeat("flag,", 30) + v}}}}
	}
	cs := New(env("one"), env("three"), nil, time.Now()).Changes
	if len(cs) != 1 || cs[0].Title != "The app's agent's FLAGS changed (+5 −3 chars)" {
		t.Errorf("changes = %+v", cs)
	}
}

func TestStatsOfAVeryLongLineCountWhatChanged(t *testing.T) {
	middle := strings.Repeat("alpha beta gamma ", 800)
	_, stats := unifiedDiff("first "+middle+"last", "opening "+middle+"end")
	if stats.AddedChars != len("opening")+len("end") || stats.RemovedChars != len("first")+len("last") {
		t.Errorf("stats = %+v", stats)
	}
}

func TestAWordMovedInAVeryLongLineIsCounted(t *testing.T) {
	around := strings.Repeat("alpha beta gamma ", 800)
	_, stats := unifiedDiff(around+"do not push but do commit "+around, around+"do push but do not commit "+around)
	if stats.AddedChars != len("not") || stats.RemovedChars != len("not") {
		t.Errorf("stats = %+v", stats)
	}
}

func TestNamesMaskedAlikeAreComparedTogether(t *testing.T) {
	const early, late = "source snapshot-zsh-abcdefghijkl.sh", "source snapshot-zsh-mnopqrstuvwx.sh"
	ran := func(first, second string) *Snapshot {
		exec := map[string]any{early: map[string]any{"phases": []any{first}, "count": 1.0}, late: map[string]any{"phases": []any{second}, "count": 1.0}}
		return &Snapshot{Harness: "claude", Filesystem: map[string]any{"darwin/arm64": map[string]any{"exec": exec}}}
	}
	if d := New(ran("startup", "turn"), ran("turn", "startup"), nil, time.Now()); len(d.Changes) != 0 {
		t.Errorf("random names that swapped places are a change: %+v", d.Changes)
	}
	if d := New(ran("startup", "startup"), ran("startup", "turn"), nil, time.Now()); len(d.Changes) == 0 {
		t.Error("a phase only the second command ran in was lost")
	}
	was := steadyTree(map[string]any{early: "v1", late: "same"})
	now := steadyTree(map[string]any{early: "v1", late: "CHANGED"})
	if reflect.DeepEqual(was, now) {
		t.Errorf("a value under a name masked alike was lost: %v", now)
	}
}

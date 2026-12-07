package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func admitRepo(root string, global bool, calls map[string]int) func(cwd, target string, isDir bool) bool {
	gitDir := filepath.Join(root, ".git")
	return func(cwd, target string, isDir bool) bool {
		if calls != nil {
			calls[cwd+"\x00"+target]++
		}
		return hookrun.AdmitExistingTarget(cwd, target, isDir, func(dir, _ string) bool {
			if dir == "" {
				return global
			}
			return dir == gitDir
		})
	}
}

type refusalCase struct {
	name    string
	call    string
	refused func(global bool) bool
}

func always(v bool) func(bool) bool { return func(bool) bool { return v } }

func refusalConversation(cases []refusalCase, parallel ...string) []string {
	lines := []string{`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T16:00:00Z","content":"made-up"}`}
	step := 1
	for _, c := range cases {
		lines = append(lines, callLine(step, c.call), resultLine(step+1))
		step += 2
	}
	lines = append(lines, callLine(step, parallel...))
	for i := range parallel {
		lines = append(lines, resultLine(step+1+i))
	}
	return append(lines, replyLine(step+1+len(parallel)))
}

func TestAntigravityHistoryWithholdsRefusedToolContent(t *testing.T) {
	g, root, opts := collectedRig(t)
	hookruntest.WriteFile(t, root, "x.txt", "made-up\n")
	excluded := excludedFile(t)
	outside := t.TempDir()
	hookruntest.WriteFile(t, outside, "notes.txt", "made-up\n")
	cases := []refusalCase{
		{"an admitted absolute read", readCall(filepath.Join(root, "x.txt")), always(false)},
		{"a relative read inside the workspace", readCall("x.txt"), always(false)},
		{"a view of an excluded repository", `{"name":"view_file","args":{"AbsolutePath":"` + hookruntest.InJSON(excluded) + `"}}`, always(true)},
		{"a read of an excluded repository", readCall(excluded), always(true)},
		{"a grep of an excluded repository", `{"name":"grep_search","args":{"SearchPath":"` + hookruntest.InJSON(filepath.Dir(excluded)) + `","Query":"made-up"}}`, always(true)},
		{"a listing of a folder in no repository", `{"name":"list_dir","args":{"DirectoryPath":"` + hookruntest.InJSON(outside) + `"}}`, func(global bool) bool { return !global }},
		{"a file in no repository", readCall(filepath.Join(outside, "notes.txt")), always(false)},
		{"a home-relative path", readCall("~/x.txt"), always(true)},
		{"a missing file", readCall(filepath.Join(root, "gone.txt")), always(true)},
		{"arguments that are not an object", `{"name":"read_file","args":"made-up"}`, always(true)},
		{"a path that is not a string", `{"name":"read_file","args":{"Path":7}}`, always(true)},
		{"a null path", `{"name":"read_file","args":{"Path":null}}`, always(true)},
		{"a path tool without a path", `{"name":"read_file","args":{"Query":"made-up"}}`, always(true)},
		{"a tool that names no path", `{"name":"run_command","args":{"CommandLine":"made-up"}}`, always(false)},
	}
	g.conversation(histA, refusalConversation(cases, readCall(filepath.Join(root, "x.txt")), readCall(excluded))...)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	for _, global := range []bool{false, true} {
		t.Run("global="+strconv.FormatBool(global), func(t *testing.T) {
			opts.AdmitPath = admitRepo(root, global, nil)
			records, count := g.read(histA, opts)
			plan := opts
			plan.IncludeSupplemental = false
			if _, estimate := g.read(histA, plan); estimate != count {
				t.Errorf("pass 1 counted %d, pass 2 sent %d", estimate, count)
			}
			calls := byToolCallID(records, semconv.TermaToolCallEvent)
			results := byToolCallID(records, semconv.TermaToolResultEvent)
			for i, c := range cases {
				id := "step-" + strconv.Itoa(2*i+2)
				call, sent := calls[id]
				if !sent {
					t.Errorf("%s: the tool call itself was dropped", c.name)
					continue
				}
				_, args := call.attr(semconv.GenAIToolCallArgumentsKey)
				_, result := results[id]
				if want := !c.refused(global); args != want || result != want {
					t.Errorf("%s: arguments sent %v, result sent %v, want %v", c.name, args, result, want)
				}
			}
			first, second := "step-"+strconv.Itoa(2*len(cases)+2), "step-"+strconv.Itoa(2*len(cases)+3)
			if _, ok := calls[first].attr(semconv.GenAIToolCallArgumentsKey); !ok {
				t.Error("the admitted call in a parallel batch lost its arguments")
			}
			if _, ok := calls[second].attr(semconv.GenAIToolCallArgumentsKey); ok {
				t.Error("the excluded call in a parallel batch kept its arguments")
			}
			if _, ok := results[first]; ok {
				t.Error("a parallel batch with an excluded call sent a result")
			}
			if _, ok := results[second]; ok {
				t.Error("a parallel batch with an excluded call sent the excluded result")
			}
			if len(named(records, semconv.TermaUserMessageEvent)) != 1 || len(named(records, semconv.TermaAssistantMessageEvent)) != 1 {
				t.Error("withholding tool content dropped the prompt or the reply")
			}
		})
	}
}

func TestAntigravityHistoryWithoutAdmitPathWithholdsPathTools(t *testing.T) {
	g, root, opts := collectedRig(t)
	hookruntest.WriteFile(t, root, "x.txt", "made-up\n")
	cases := []refusalCase{
		{"an admitted read", readCall(filepath.Join(root, "x.txt")), always(true)},
		{"a command", `{"name":"run_command","args":{"CommandLine":"made-up"}}`, always(false)},
	}
	g.conversation(histA, refusalConversation(cases)...)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	opts.AdmitPath = nil
	records, count := g.read(histA, opts)
	if _, estimate := g.read(histA, agents.HistoryReadOptions{}); estimate != count || count == 0 {
		t.Fatalf("pass 1 counted %d, pass 2 sent %d", estimate, count)
	}
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	results := byToolCallID(records, semconv.TermaToolResultEvent)
	for i, c := range cases {
		id := "step-" + strconv.Itoa(2*i+2)
		_, args := calls[id].attr(semconv.GenAIToolCallArgumentsKey)
		_, result := results[id]
		if want := !c.refused(false); args != want || result != want {
			t.Errorf("%s: arguments sent %v, result sent %v, want %v", c.name, args, result, want)
		}
	}
}

func TestAntigravityHistoryJudgesEachPathOnce(t *testing.T) {
	g, root, opts := collectedRig(t)
	hookruntest.WriteFile(t, root, "x.txt", "made-up\n")
	read := readCall(filepath.Join(root, "x.txt"))
	g.conversation(histA, refusalConversation([]refusalCase{{call: read}, {call: read}, {call: read}}, read, read)...)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	seen := map[string]int{}
	opts.AdmitPath = admitRepo(root, false, seen)
	records, _ := g.read(histA, opts)
	if len(seen) != 1 {
		t.Fatalf("judged %d distinct paths, want 1: %v", len(seen), seen)
	}
	for key, n := range seen {
		if n != 1 {
			t.Errorf("judged %q %d times, want once", key, n)
		}
	}
	if results := byToolCallID(records, semconv.TermaToolResultEvent); len(results) != 5 {
		t.Errorf("results = %d, want 5", len(results))
	}
}

func TestAntigravityHistoryJudgesRelativePathsInEveryRecordedCwd(t *testing.T) {
	g, root, opts := collectedRig(t)
	hookruntest.WriteFile(t, root, "x.txt", "made-up\n")
	hookruntest.WriteFile(t, root, "sub/other.txt", "made-up\n")
	cases := []refusalCase{
		{"a relative read", readCall("x.txt"), nil},
		{"an absolute read", readCall(filepath.Join(root, "x.txt")), always(false)},
	}
	g.conversation(histA, refusalConversation(cases)...)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	for _, tc := range []struct {
		name    string
		meta    string
		refused bool
	}{
		{"no meta", "", false},
		{"a meta cwd at the workspace", `{"cwd":"` + hookruntest.InJSON(root) + `"}`, false},
		{"a meta cwd in a subfolder without the file", `{"cwd":"` + hookruntest.InJSON(filepath.Join(root, "sub")) + `"}`, true},
		{"an unreadable meta", `not json`, true},
		{"a second workspace without the file", "", true},
		{"a symlinked conversations folder", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conversations := filepath.Join(g.appData, "conversations")
			_ = os.Remove(filepath.Join(conversations, histA+".meta"))
			switch tc.name {
			case "a second workspace without the file":
				second := repoWorkspace(root)
				second.folder = filepath.Join(root, "sub")
				g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root), second}})
				defer g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
			case "a symlinked conversations folder":
				target := t.TempDir()
				if err := os.Remove(conversations); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if err := os.Symlink(target, conversations); err != nil {
					t.Skip("no symlinks here")
				}
				defer func() { _ = os.Remove(conversations); _ = os.MkdirAll(conversations, 0o755) }()
				hookruntest.WriteFile(t, target, histA+".meta", `{"cwd":"`+hookruntest.InJSON(filepath.Join(root, "sub"))+`"}`)
			}
			if tc.meta != "" {
				writeMeta(t, g.appData, histA, tc.meta)
			}
			cases[0].refused = always(tc.refused)
			records, count := g.read(histA, opts)
			if _, estimate := g.read(histA, planOf(opts)); estimate != count {
				t.Errorf("pass 1 counted %d, pass 2 sent %d", estimate, count)
			}
			calls := byToolCallID(records, semconv.TermaToolCallEvent)
			results := byToolCallID(records, semconv.TermaToolResultEvent)
			for i, c := range cases {
				id := "step-" + strconv.Itoa(2*i+2)
				_, args := calls[id].attr(semconv.GenAIToolCallArgumentsKey)
				_, result := results[id]
				if want := !c.refused(false); args != want || result != want {
					t.Errorf("%s: arguments sent %v, result sent %v, want %v", c.name, args, result, want)
				}
			}
		})
	}
}

func TestAntigravityHistoryRefusesJudgesEachPathWithTheFewestLookups(t *testing.T) {
	read := func(p string) json.RawMessage { return json.RawMessage(`{"Path":"` + hookruntest.InJSON(p) + `"}`) }
	abs := filepath.Join(t.TempDir(), "x.txt")
	refuses := antigravityHistoryRefuses(func() []string {
		t.Fatal("looked up the session's cwds without an AdmitPath")
		return nil
	}, nil)
	if !refuses("read_file", read(abs)) || !refuses("read_file", read("x.txt")) {
		t.Error("a path tool was admitted without an AdmitPath")
	}
	if refuses("run_command", json.RawMessage(`{"CommandLine":"made-up"}`)) {
		t.Error("a tool that names no path was refused")
	}

	looked, calls := 0, map[string]int{}
	admit := func(cwd, target string, isDir bool) bool {
		calls[cwd+"\x00"+target]++
		return cwd != "" || filepath.IsAbs(target)
	}
	refuses = antigravityHistoryRefuses(func() []string { looked++; return []string{"/a", "/b", ""} }, admit)
	for range 2 {
		if refuses("read_file", read(abs)) {
			t.Error("an admitted absolute path was refused")
		}
		if !refuses("read_file", read("rel.txt")) {
			t.Error("a relative path one cwd refuses was admitted")
		}
	}
	if looked != 1 {
		t.Errorf("looked up the cwds %d times, want once", looked)
	}
	want := map[string]int{"\x00" + abs: 1, "/a\x00rel.txt": 1, "/b\x00rel.txt": 1, "\x00rel.txt": 1}
	if len(calls) != len(want) {
		t.Errorf("admit calls = %v, want %v", calls, want)
	}
	for key, n := range want {
		if calls[key] != n {
			t.Errorf("admit(%q) ran %d times, want %d", key, calls[key], n)
		}
	}

	clear(calls)
	refuses = antigravityHistoryRefuses(func() []string { return nil }, admit)
	if !refuses("read_file", read(abs)) || len(calls) != 0 {
		t.Errorf("with no cwd known: refused %v, admit calls %v", refuses("read_file", read(abs)), calls)
	}
}

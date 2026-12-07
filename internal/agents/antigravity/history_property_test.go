package antigravity

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type agyCall struct{ kind, name, status, target, payload string }

func (c agyCall) args() string {
	m := map[string]string{"TargetFile": c.target, "CodeContent": c.payload}
	switch c.name {
	case "read_file":
		m = map[string]string{"Path": c.target}
	case "run_command":
		m = map[string]string{"CommandLine": c.payload}
	case "invoke_subagent":
		m = map[string]string{"Prompt": c.payload}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func (c agyCall) failed() bool { return c.kind == "ERROR_MESSAGE" || c.status != "DONE" }

type agyWantCall struct {
	name, status, turn, args string
	step                     int64
	refused                  bool
}

type agyWant struct {
	calls            map[string]agyWantCall
	touched, results map[string]string
	tainted          map[string]bool
	models, prompts  int
}

type agyRun struct {
	records        []historyRecord
	sent, estimate int
}

func agyBuild(fx [][][]agyCall, admit func(target string) bool) ([]string, agyWant) {
	w := agyWant{calls: map[string]agyWantCall{}, touched: map[string]string{}, results: map[string]string{}, tainted: map[string]bool{}}
	var lines []string
	step := 0
	line := func(kind, status, extra string) {
		lines = append(lines, fmt.Sprintf(`{"step_index":%d,"type":"%s","status":"%s","created_at":"2026-11-20T16:%02d:%02dZ"%s}`, step, kind, status, step/60, step%60, extra))
		step++
	}
	const usage = `,"model":"gemini-3.8-flash-low","input_tokens":5,"output_tokens":1`
	for _, turn := range fx {
		turnID := "turn-" + strconv.Itoa(step+1)
		line("USER_INPUT", "DONE", `,"content":"made-up prompt"`)
		w.prompts++
		for _, batch := range turn {
			var calls []string
			tainted := false
			for _, c := range batch {
				calls = append(calls, `{"name":"`+c.name+`","args":`+c.args()+`}`)
				tainted = tainted || c.target != "" && !admit(c.target)
			}
			line("PLANNER_RESPONSE", "DONE", usage+`,"tool_calls":[`+strings.Join(calls, ",")+`]`)
			w.models++
			for _, c := range batch {
				id := "step-" + strconv.Itoa(step)
				wc := agyWantCall{name: c.name, status: "completed", turn: turnID, step: int64(step), refused: c.target != "" && !admit(c.target)}
				if c.failed() {
					wc.status = "error"
				}
				if !wc.refused {
					wc.args = c.args()
				}
				w.calls[id] = wc
				if !c.failed() && antigravityEditTools[c.name] {
					w.touched[id] = c.target
				}
				extra := ""
				if c.status == "ERROR" {
					extra = `,"error":"made-up failure"`
				}
				if c.kind == "GENERIC" || c.kind == "INVOKE_SUBAGENT" {
					extra += `,"content":"made-up result ` + c.payload + `"`
				}
				if c.kind == "GENERIC" && tainted {
					w.tainted[id] = true
				} else if c.kind == "GENERIC" {
					w.results[id] = "made-up result " + c.payload
				}
				line(c.kind, c.status, extra)
			}
		}
		line("PLANNER_RESPONSE", "DONE", usage+`,"content":"made-up reply"`)
		w.models++
	}
	return lines, w
}

func agyDecode(v *commonpb.AnyValue) any {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_IntValue:
		return x.IntValue
	case *commonpb.AnyValue_BoolValue:
		return x.BoolValue
	case *commonpb.AnyValue_DoubleValue:
		return x.DoubleValue
	case *commonpb.AnyValue_ArrayValue:
		out := []any{}
		for _, e := range x.ArrayValue.GetValues() {
			out = append(out, agyDecode(e))
		}
		return out
	case *commonpb.AnyValue_KvlistValue:
		out := map[string]any{}
		for _, kv := range x.KvlistValue.GetValues() {
			out[kv.GetKey()] = agyDecode(kv.GetValue())
		}
		return out
	}
	return nil
}

func agyJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func checkAntigravityBatchInvariants(run agyRun, w agyWant) []string {
	var v []string
	bad := func(format string, a ...any) { v = append(v, fmt.Sprintf(format, a...)) }
	if run.estimate != run.sent || run.sent != len(run.records) {
		bad("pass 1 counted %d, pass 2 sent %d records counting %d", run.estimate, len(run.records), run.sent)
	}
	var last uint64
	seen := map[string]bool{}
	models, prompts := 0, 0
	for i, r := range run.records {
		if r.nanos <= last {
			bad("record %d (%s) at %d is not after %d", i, r.name, r.nanos, last)
		}
		last = r.nanos
		id := r.str(semconv.GenAIToolCallIDKey)
		if seen[r.name+id] && id != "" {
			bad("%s: %s sent twice", id, r.name)
		}
		seen[r.name+id] = true
		step, _ := r.attr(semconv.TermaStepIndexKey)
		switch r.name {
		case semconv.TermaModelCallEvent:
			models++
		case semconv.TermaUserMessageEvent:
			prompts++
		case semconv.TermaToolCallEvent:
			wc, ok := w.calls[id]
			if !ok {
				bad("%s: %s call sent for a step that ran no call", id, r.str(semconv.GenAIToolNameKey))
				continue
			}
			got := r.str(semconv.GenAIToolNameKey) + "/" + r.str(semconv.TermaOperationStatusKey) + "/" + r.str(semconv.TermaTurnIDKey)
			if want := wc.name + "/" + wc.status + "/" + wc.turn; got != want || step.GetIntValue() != wc.step {
				bad("%s = %s at step %d, want %s at step %d", id, got, step.GetIntValue(), want, wc.step)
			}
			args, has := r.attr(semconv.GenAIToolCallArgumentsKey)
			switch {
			case wc.refused && has:
				bad("%s: arguments sent for a refused %s call: %s", id, wc.name, agyJSON(agyDecode(args)))
			case !wc.refused && !has:
				bad("%s: arguments of an admitted %s call missing", id, wc.name)
			case has && agyJSON(agyDecode(args)) != wc.args:
				bad("%s: arguments %s, want %s", id, agyJSON(agyDecode(args)), wc.args)
			}
		case semconv.TermaFilesTouchedEvent:
			want, ok := w.touched[id]
			paths, _ := r.attr(semconv.TermaFilesPathsKey)
			switch {
			case !ok:
				bad("%s: files touched %s for a step with no edit that ran", id, agyJSON(agyDecode(paths)))
			case agyJSON(agyDecode(paths)) != agyJSON([]any{want}) || step.GetIntValue() != w.calls[id].step || r.str(semconv.GenAIToolNameKey) != w.calls[id].name:
				bad("%s: files touched %s by %s at step %d, want [%s] by %s", id, agyJSON(agyDecode(paths)), r.str(semconv.GenAIToolNameKey), step.GetIntValue(), want, w.calls[id].name)
			}
		case semconv.TermaToolResultEvent:
			want, ok := w.results[id]
			switch got := r.str(semconv.GenAIToolCallResultKey); {
			case w.tainted[id]:
				bad("%s: result %q sent from a batch with a refused call", id, got)
			case !ok:
				bad("%s: result %q for a step with no result", id, got)
			case got != want:
				bad("%s: result %q, want %q", id, got, want)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(w.calls)) {
		if !seen[semconv.TermaToolCallEvent+id] {
			bad("%s: %s tool call missing", id, w.calls[id].name)
		}
		if _, ok := w.touched[id]; ok && !seen[semconv.TermaFilesTouchedEvent+id] {
			bad("%s: files touched missing", id)
		}
		if _, ok := w.results[id]; ok && !seen[semconv.TermaToolResultEvent+id] {
			bad("%s: result missing", id)
		}
	}
	if models != w.models || prompts != w.prompts {
		bad("model calls %d, prompts %d, want %d and %d", models, prompts, w.models, w.prompts)
	}
	return v
}

func agyRepo(tb testing.TB, dir string, files ...string) string {
	tb.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		tb.Skip("git not installed")
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"remote", "add", "origin", "https://github.com/acme/" + filepath.Base(dir) + ".git"}} {
		if _, err := gitx.Git(context.Background(), dir, args...); err != nil {
			tb.Fatalf("git %v: %v", args, err)
		}
	}
	resolved, _ := filepath.EvalSymlinks(dir)
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(resolved, f), []byte("made-up\n"), 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	return resolved
}

func agyAdmit(root string) func(cwd, target string, isDir bool) bool {
	gitDir := filepath.Join(root, ".git")
	return func(cwd, target string, isDir bool) bool {
		return hookrun.AdmitExistingTarget(cwd, target, isDir, func(dir, _ string) bool { return dir == gitDir })
	}
}

func agyReplay(tb testing.TB, dir, root string, lines []string, admit func(cwd, target string, isDir bool) bool) agyRun {
	tb.Helper()
	appData := filepath.Join(dir, ".gemini", "antigravity-cli")
	transcript := filepath.Join(appData, "brain", histA, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		tb.Fatal(err)
	}
	var entry, all []byte
	entry = protowire.AppendTag(entry, 1, protowire.BytesType)
	entry = protowire.AppendString(entry, histA)
	entry = protowire.AppendTag(entry, 2, protowire.BytesType)
	entry = protowire.AppendBytes(entry, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}}))
	all = protowire.AppendTag(all, 1, protowire.BytesType)
	all = protowire.AppendBytes(all, entry)
	if err := os.WriteFile(filepath.Join(appData, antigravitySummariesName), all, 0o644); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		tb.Fatal(err)
	}
	file := agents.HistoryFile{Path: transcript, SessionID: histA, SourceSystem: "antigravity"}
	var run agyRun
	for _, full := range []bool{true, false} {
		err := Agent{}.ReadHistory(context.Background(), file, agents.HistoryReadOptions{IncludeSupplemental: full, AdmitPath: admit}, func(seg agents.HistorySegment) error {
			if !full {
				run.estimate += seg.RecordCount
				return nil
			}
			run.sent += seg.RecordCount
			for _, rl := range seg.SupplementalLogs.GetResourceLogs() {
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						run.records = append(run.records, recordOf(lr))
					}
				}
			}
			return nil
		})
		if err != nil {
			tb.Fatal(err)
		}
	}
	return run
}

type agyRig struct{ a, b string }

func newAgyRig(tb testing.TB, dirA, dirB string) agyRig {
	return agyRig{a: agyRepo(tb, dirA, "a.go", "b.go"), b: agyRepo(tb, dirB, "a.go")}
}

func (g agyRig) admits(withAdmit bool) func(string) bool {
	return func(target string) bool {
		return withAdmit && strings.HasPrefix(target, g.a+string(filepath.Separator))
	}
}

func (g agyRig) check(tb testing.TB, dir string, fx [][][]agyCall, withAdmit bool) []string {
	lines, want := agyBuild(fx, g.admits(withAdmit))
	var admit func(cwd, target string, isDir bool) bool
	if withAdmit {
		admit = agyAdmit(g.a)
	}
	return checkAntigravityBatchInvariants(agyReplay(tb, dir, g.a, lines, admit), want)
}

func agyGenerate(pick func(n int) int, g agyRig) [][][]agyCall {
	targets := []string{filepath.Join(g.a, "a.go"), filepath.Join(g.a, "b.go"), filepath.Join(g.b, "a.go")}
	n := 0
	turns := make([][][]agyCall, 1+pick(4))
	for t := range turns {
		turns[t] = make([][]agyCall, 1+pick(2))
		for i := range turns[t] {
			turns[t][i] = make([]agyCall, 1+pick(6))
			for j := range turns[t][i] {
				n++
				c := agyCall{payload: "p" + strconv.Itoa(n), target: targets[pick(3)], status: []string{"DONE", "DONE", "DONE", "ERROR", "INVALID"}[pick(5)]}
				switch pick(4) {
				case 0:
					c.kind, c.name = "CODE_ACTION", []string{"write_to_file", "replace_file_content"}[pick(2)]
				case 1:
					c.kind, c.name, c.target = "INVOKE_SUBAGENT", "invoke_subagent", ""
				case 2:
					c.kind, c.name = "GENERIC", "read_file"
				default:
					c.kind, c.name, c.target = "GENERIC", "run_command", ""
				}
				if pick(6) == 0 {
					c.kind = "ERROR_MESSAGE"
				}
				turns[t][i][j] = c
			}
		}
	}
	return turns
}

func TestAntigravityParallelBatchAndAdmitProperty(t *testing.T) {
	g := newAgyRig(t, t.TempDir(), t.TempDir())
	report := func(t *testing.T, label string, v []string) {
		t.Helper()
		for _, msg := range v {
			t.Errorf("%s: %s", label, msg)
		}
	}
	t.Run("TriggerExcludedPathGenericOnly", func(t *testing.T) {
		fx := [][][]agyCall{{
			{{"GENERIC", "read_file", "DONE", filepath.Join(g.a, "a.go"), "one"}},
			{{"GENERIC", "read_file", "DONE", filepath.Join(g.b, "a.go"), "two"}, {"GENERIC", "run_command", "DONE", "", "three"}},
			{{"GENERIC", "run_command", "DONE", "", "four"}},
		}}
		report(t, "AdmitPath admitting repoA", g.check(t, t.TempDir(), fx, true))
		report(t, "AdmitPath == nil", g.check(t, t.TempDir(), fx, false))
	})
	t.Run("TriggerMixedBatchAllAdmitted", func(t *testing.T) {
		fx := [][][]agyCall{{
			{
				{"CODE_ACTION", "write_to_file", "DONE", filepath.Join(g.a, "a.go"), "w1"},
				{"INVOKE_SUBAGENT", "invoke_subagent", "DONE", "", "s1"},
				{"GENERIC", "run_command", "DONE", "", "r1"},
				{"CODE_ACTION", "write_to_file", "ERROR", filepath.Join(g.a, "a.go"), "w2"},
			},
			{{"CODE_ACTION", "write_to_file", "DONE", filepath.Join(g.a, "b.go"), "w3"}, {"CODE_ACTION", "write_to_file", "DONE", filepath.Join(g.a, "b.go"), "w4"}},
		}}
		report(t, "all admitted", g.check(t, t.TempDir(), fx, true))
	})
	t.Run("RandomizedBatches", func(t *testing.T) {
		r := rand.New(rand.NewPCG(71, 6))
		for i := range 200 {
			fx := agyGenerate(r.IntN, g)
			if v := g.check(t, t.TempDir(), fx, i%3 != 0); len(v) > 0 {
				t.Fatalf("iteration %d (admit %v): %d violations, first %q, fixture %+v", i, i%3 != 0, len(v), v[0], fx)
			}
		}
	})
}

func FuzzAntigravityParallelBatch(f *testing.F) {
	f.Add([]byte{1, 0, 2, 2, 0, 2, 0, 0, 1, 0, 1, 0, 0, 3, 0})
	f.Add([]byte{1, 0, 0, 3, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 3, 3, 0})
	f.Add([]byte{0, 3, 1, 5, 2, 4, 3, 1, 2, 0, 5, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0})
	g := newAgyRig(f, f.TempDir(), f.TempDir())
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 512 {
			return
		}
		i := 1
		pick := func(n int) int {
			if i >= len(data) {
				return 0
			}
			i++
			return int(data[i-1]) % n
		}
		fx := agyGenerate(pick, g)
		if v := g.check(t, t.TempDir(), fx, data[0]%3 != 0); len(v) > 0 {
			t.Fatalf("%d violations, first %q, fixture %+v", len(v), v[0], fx)
		}
	})
}

func agySynth(w agyWant) agyRun {
	var run agyRun
	add := func(name string, kvs ...*commonpb.KeyValue) {
		run.records = append(run.records, historyRecord{name: name, nanos: uint64(len(run.records) + 1), attrs: kvs})
	}
	kv := func(k string, v any) *commonpb.KeyValue {
		return &commonpb.KeyValue{Key: k, Value: antigravityAnyValue(v)}
	}
	for range w.prompts {
		add(semconv.TermaUserMessageEvent)
	}
	for range w.models {
		add(semconv.TermaModelCallEvent)
	}
	for _, id := range slices.Sorted(maps.Keys(w.calls)) {
		c := w.calls[id]
		kvs := []*commonpb.KeyValue{kv(semconv.GenAIToolCallIDKey, id), kv(semconv.GenAIToolNameKey, c.name), kv(semconv.TermaOperationStatusKey, c.status), kv(semconv.TermaTurnIDKey, c.turn), kv(semconv.TermaStepIndexKey, c.step)}
		if c.args != "" {
			var m map[string]any
			_ = json.Unmarshal([]byte(c.args), &m)
			kvs = append(kvs, kv(semconv.GenAIToolCallArgumentsKey, m))
		}
		add(semconv.TermaToolCallEvent, kvs...)
		if p, ok := w.touched[id]; ok {
			add(semconv.TermaFilesTouchedEvent, kv(semconv.GenAIToolCallIDKey, id), kv(semconv.GenAIToolNameKey, c.name), kv(semconv.TermaStepIndexKey, c.step), kv(semconv.TermaFilesPathsKey, []string{p}))
		}
		if text, ok := w.results[id]; ok {
			add(semconv.TermaToolResultEvent, kv(semconv.GenAIToolCallIDKey, id), kv(semconv.GenAIToolCallResultKey, text))
		}
	}
	run.sent, run.estimate = len(run.records), len(run.records)
	return run
}

func agyFind(run *agyRun, name, id string) *historyRecord {
	for i := range run.records {
		if run.records[i].name == name && run.records[i].str(semconv.GenAIToolCallIDKey) == id {
			return &run.records[i]
		}
	}
	return nil
}

func agySet(r *historyRecord, key string, v *commonpb.AnyValue) {
	for _, kv := range r.attrs {
		if kv.GetKey() == key {
			kv.Value = v
			return
		}
	}
	r.attrs = append(r.attrs, &commonpb.KeyValue{Key: key, Value: v})
}

func TestAntigravityBatchCheckerRejectsViolations(t *testing.T) {
	a, b := filepath.FromSlash("/made-up/a"), filepath.FromSlash("/made-up/b")
	g := agyRig{a: a, b: b}
	mixed := [][][]agyCall{{
		{{"CODE_ACTION", "write_to_file", "DONE", filepath.Join(a, "a.go"), "w1"}, {"INVOKE_SUBAGENT", "invoke_subagent", "DONE", "", "s1"}, {"GENERIC", "run_command", "DONE", "", "r1"}},
		{{"CODE_ACTION", "write_to_file", "DONE", filepath.Join(a, "b.go"), "w3"}, {"CODE_ACTION", "write_to_file", "DONE", filepath.Join(a, "b.go"), "w4"}},
	}}
	excluded := [][][]agyCall{{{{"GENERIC", "read_file", "DONE", filepath.Join(b, "a.go"), "two"}, {"GENERIC", "run_command", "DONE", "", "three"}}}}
	_, mixedWant := agyBuild(mixed, g.admits(true))
	_, excludedWant := agyBuild(excluded, g.admits(true))
	excludedOpen := agyWant{calls: excludedWant.calls, touched: excludedWant.touched, tainted: map[string]bool{}, models: excludedWant.models, prompts: excludedWant.prompts,
		results: map[string]string{"step-3": "made-up result three"}}
	for name, w := range map[string]agyWant{"mixed": mixedWant, "excluded": excludedWant} {
		if v := checkAntigravityBatchInvariants(agySynth(w), w); len(v) != 0 {
			t.Fatalf("%s: a conforming run was rejected: %v", name, v)
		}
	}
	for _, tc := range []struct {
		name   string
		want   agyWant
		base   agyWant
		mutate func(run *agyRun)
	}{
		{"dropped CODE_ACTION call", mixedWant, mixedWant, func(run *agyRun) {
			run.records = slices.DeleteFunc(run.records, func(r historyRecord) bool {
				return r.name == semconv.TermaToolCallEvent && r.str(semconv.GenAIToolCallIDKey) == "step-2"
			})
			run.sent, run.estimate = len(run.records), len(run.records)
		}},
		{"shifted step-4 name and arguments", mixedWant, mixedWant, func(run *agyRun) {
			r := agyFind(run, semconv.TermaToolCallEvent, "step-4")
			agySet(r, semconv.GenAIToolNameKey, antigravityAnyValue("write_to_file"))
			src, _ := agyFind(run, semconv.TermaToolCallEvent, "step-2").attr(semconv.GenAIToolCallArgumentsKey)
			agySet(r, semconv.GenAIToolCallArgumentsKey, src)
		}},
		{"swapped arguments between same-name CODE_ACTIONs", mixedWant, mixedWant, func(run *agyRun) {
			x, y := agyFind(run, semconv.TermaToolCallEvent, "step-6"), agyFind(run, semconv.TermaToolCallEvent, "step-7")
			ax, _ := x.attr(semconv.GenAIToolCallArgumentsKey)
			ay, _ := y.attr(semconv.GenAIToolCallArgumentsKey)
			agySet(x, semconv.GenAIToolCallArgumentsKey, ay)
			agySet(y, semconv.GenAIToolCallArgumentsKey, ax)
		}},
		{"dropped files touched", mixedWant, mixedWant, func(run *agyRun) {
			agySet(agyFind(run, semconv.TermaFilesTouchedEvent, "step-6"), semconv.GenAIToolCallIDKey, antigravityAnyValue("step-9"))
		}},
		{"leaked excluded arguments", excludedWant, excludedWant, func(run *agyRun) {
			agySet(agyFind(run, semconv.TermaToolCallEvent, "step-2"), semconv.GenAIToolCallArgumentsKey, antigravityAnyValue(map[string]any{"Path": filepath.Join(b, "a.go")}))
		}},
		{"result sent from a tainted batch", excludedWant, excludedOpen, func(*agyRun) {}},
		{"time going backwards", mixedWant, mixedWant, func(run *agyRun) { run.records[3].nanos = run.records[2].nanos }},
		{"pass 1 and pass 2 disagree", mixedWant, mixedWant, func(run *agyRun) { run.estimate++ }},
	} {
		run := agySynth(tc.base)
		tc.mutate(&run)
		if v := checkAntigravityBatchInvariants(run, tc.want); len(v) == 0 {
			t.Errorf("%s: not rejected", tc.name)
		}
	}
}

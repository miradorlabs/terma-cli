package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const agyEquivID = "e9a1c3d5-58b6-45c8-b60c-70d2e4448a71"

var agyEquivCompared = map[string]bool{
	semconv.TermaUserMessageEvent:      true,
	semconv.TermaModelCallEvent:        true,
	semconv.TermaAssistantMessageEvent: true,
	semconv.TermaToolCallEvent:         true,
	semconv.TermaToolResultEvent:       true,
	semconv.TermaFilesTouchedEvent:     true,
}

var agyEquivLiveOnly = []string{
	semconv.TermaInvocationNumberKey, semconv.TermaInvocationInitialStepsKey, semconv.TermaExecutionNumberKey,
	semconv.TermaMainAgentVersionKey, semconv.TermaObservationIDKey, semconv.TermaCheckoutIDKey,
	semconv.VCSRepositoryURLFullKey, semconv.VCSOwnerNameKey, semconv.VCSRepositoryNameKey, semconv.VCSProviderNameKey,
	semconv.TermaSessionHistoricalKey, semconv.TermaEvidenceSourceKey,
	hookrun.AttrProjectID,
}

func agyCanonical(name, sid string, attrs map[string]any, repoA string) string {
	out := map[string]any{"event": name, "session": sid}
	for k, v := range attrs {
		if !slices.Contains(agyEquivLiveOnly, k) {
			out[k] = v
		}
	}
	if paths, ok := out[semconv.TermaFilesPathsKey].([]any); ok {
		rel := []any{}
		for _, p := range paths {
			s, _ := p.(string)
			if r, err := filepath.Rel(repoA, s); err == nil && filepath.IsAbs(s) {
				s = filepath.ToSlash(r)
			}
			rel = append(rel, s)
		}
		out[semconv.TermaFilesPathsKey] = rel
	}
	return agyJSON(out)
}

func agyEquivalence(t *testing.T, fx [][][]agyCall, a string) (live, history []string) {
	t.Helper()
	g := newHistoryRig(t)
	appData := g.t3AppData("antigravity", "abc")
	provider := filepath.Dir(appData)
	dbPath := filepath.Join(appData, "conversations", agyEquivID+".db")
	transcript := filepath.Join(appData, "brain", agyEquivID, ".system_generated", "logs", antigravityTranscriptName)
	for _, dir := range []string{filepath.Dir(transcript), filepath.Dir(dbPath)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	g.summaryIn(appData, agyEquivID, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(a)}})
	policy := hookruntest.Admitting(a)
	policy.IncludePrompts, policy.IncludeToolContent = true, true
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	stateDir := t.TempDir()
	run := func(h func(context.Context, hookrun.Env) error, invocation, steps int) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"conversationId": agyEquivID, "workspacePaths": []string{a}, "transcriptPath": dbPath,
			"modelName": "gemini-3.8-flash-low", "invocationNum": invocation, "initialNumSteps": steps,
		})
		env := hookrun.Env{
			StateDir: stateDir, Now: time.Now(), Cwd: filepath.Join(provider, "config"),
			Policy: policy, Agents: []string{Agent{}.Name()},
			Stdin: bytes.NewReader(body), Stdout: &bytes.Buffer{}, Spool: sp, Version: "test",
		}
		if err := h(context.Background(), env); err != nil {
			t.Fatal(err)
		}
	}
	lines, _ := agyBuild(fx, func(string) bool { return true })
	written := 0
	for i, turn := range fx {
		end := written + 2
		for _, batch := range turn {
			end += 1 + len(batch)
		}
		run(preInvocation, i+1, written)
		if err := os.WriteFile(transcript, []byte(strings.Join(lines[:end], "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		run(postInvocation, i+1, written)
		written = end
	}
	for _, e := range hookruntest.Spooled(t, sp) {
		if agyEquivCompared[e.Name] {
			live = append(live, agyCanonical(e.Name, e.SessionID, e.Attrs, a))
		}
	}
	records, _ := g.read(agyEquivID, agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: agyAdmit(a)})
	for _, r := range records {
		if !agyEquivCompared[r.name] {
			continue
		}
		attrs := map[string]any{}
		for _, kv := range r.attrs {
			attrs[kv.GetKey()] = agyDecode(kv.GetValue())
		}
		sid, _ := attrs[semconv.SessionIDKey].(string)
		delete(attrs, semconv.SessionIDKey)
		var normalized map[string]any
		_ = json.Unmarshal([]byte(agyJSON(attrs)), &normalized)
		history = append(history, agyCanonical(r.name, sid, normalized, a))
	}
	return live, history
}

func agyDiff(t *testing.T, live, history []string, want map[string]int) {
	t.Helper()
	slices.Sort(live)
	slices.Sort(history)
	counts := map[string]int{}
	for _, l := range live {
		var e struct {
			Event string `json:"event"`
		}
		_ = json.Unmarshal([]byte(l), &e)
		counts[e.Event]++
	}
	for name, n := range want {
		if counts[name] != n {
			t.Errorf("live sent %d %s events, want %d: the rig did not drive live capture", counts[name], name, n)
		}
	}
	for _, l := range live {
		if i := slices.Index(history, l); i >= 0 {
			history = slices.Delete(history, i, i+1)
			continue
		}
		t.Errorf("live sent, history did not: %s", l)
	}
	for _, h := range history {
		t.Errorf("history sent, live did not: %s", h)
	}
}

func TestAntigravityLiveVsHistoryEquivalence(t *testing.T) {
	a, b := hookruntest.InitRepo(t), hookruntest.InitRepo(t)
	for _, f := range []string{"a.go", "b.go"} {
		hookruntest.WriteFile(t, a, f, "made-up\n")
	}
	hookruntest.WriteFile(t, b, "a.go", "made-up\n")
	t.Run("MixedAdmittedBatch", func(t *testing.T) {
		fx := [][][]agyCall{
			{{
				{"CODE_ACTION", "write_to_file", "DONE", filepath.Join(a, "a.go"), "w1"},
				{"INVOKE_SUBAGENT", "invoke_subagent", "DONE", "", "s1"},
				{"GENERIC", "run_command", "DONE", "", "r1"},
				{"CODE_ACTION", "write_to_file", "ERROR", filepath.Join(a, "a.go"), "w2"},
			}},
			{
				{{"CODE_ACTION", "replace_file_content", "DONE", filepath.Join(a, "b.go"), "w3"}, {"GENERIC", "run_command", "DONE", "", "r2"}},
				{{"ERROR_MESSAGE", "run_command", "DONE", "", "r3"}},
			},
		}
		live, history := agyEquivalence(t, fx, a)
		agyDiff(t, live, history, map[string]int{
			semconv.TermaUserMessageEvent: 2, semconv.TermaModelCallEvent: 5, semconv.TermaAssistantMessageEvent: 2,
			semconv.TermaToolCallEvent: 7, semconv.TermaToolResultEvent: 2, semconv.TermaFilesTouchedEvent: 2,
		})
	})
	t.Run("ExcludedPathBatch", func(t *testing.T) {
		fx := [][][]agyCall{{
			{{"GENERIC", "read_file", "DONE", filepath.Join(a, "a.go"), "one"}},
			{{"GENERIC", "read_file", "DONE", filepath.Join(b, "a.go"), "two"}, {"GENERIC", "run_command", "DONE", "", "three"}},
			{{"GENERIC", "run_command", "DONE", "", "four"}},
		}}
		live, history := agyEquivalence(t, fx, a)
		agyDiff(t, live, history, map[string]int{
			semconv.TermaUserMessageEvent: 1, semconv.TermaModelCallEvent: 4, semconv.TermaAssistantMessageEvent: 1,
			semconv.TermaToolCallEvent: 4, semconv.TermaToolResultEvent: 2,
		})
	})
}

package history

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func antigravityArgs(lr *logspb.LogRecord) (string, bool) {
	for _, kv := range lr.GetAttributes() {
		if kv.GetKey() == semconv.GenAIToolCallArgumentsKey {
			b, _ := proto.Marshal(kv.GetValue())
			return string(b), true
		}
	}
	return "", false
}

func TestAntigravityHistoryWithholdsExcludedRepositoryToolContentUnderCollectAll(t *testing.T) {
	r := newAntigravityRig(t)
	repoC := r.gitRepo("repo-c", "https://github.com/someone/else.git")
	for path, body := range map[string]string{
		filepath.Join(repoC, "kept.go"):         "x",
		filepath.Join(r.repoB, "secret.go"):     "x",
		filepath.Join(r.repoA, "app-secret.go"): "x",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	view := func(path string) string {
		return `{"name":"view_file","args":{"AbsolutePath":` + antigravityJSON(path) + `}}`
	}
	grep := `{"name":"grep_search","args":{"SearchPath":` + antigravityJSON(r.repoB) + `,"Query":"made-up"}}`
	r.sessionBatches(antigravitySessA, "A",
		[]string{view(filepath.Join(repoC, "kept.go"))},
		[]string{antigravityCall("read_file", "kept.go")},
		[]string{view(filepath.Join(r.repoB, "secret.go"))},
		[]string{antigravityCall("read_file", filepath.Join(r.repoB, "secret.go"))},
		[]string{grep},
		[]string{antigravityCall("read_file", filepath.Join(r.repoA, "app-secret.go"))},
		[]string{antigravityCall("read_file", filepath.Join(repoC, "kept.go")), antigravityCall("read_file", filepath.Join(r.repoB, "secret.go"))},
	)
	r.summary(antigravitySessA, "", "", antigravityTestWorkspace{repoC, "https://github.com/someone/else.git"})

	for _, planFirst := range []bool{false, true} {
		if sum := r.upload(twoOrgState(r.now, true), planFirst); sum.SentSessions != 1 {
			t.Fatalf("plan first %v: sent %d sessions: %+v", planFirst, sum.SentSessions, sum)
		}
		got := antigravityOf(r.logs["project-p"], antigravitySessA)
		calls := antigravityNamed(got, semconv.TermaToolCallEvent)
		if len(calls) != 8 {
			t.Fatalf("plan first %v: tool calls = %d, want every call kept without its content", planFirst, len(calls))
		}
		var kept []string
		for _, lr := range calls {
			id, _ := antigravityStr(lr, semconv.GenAIToolCallIDKey)
			args, ok := antigravityArgs(lr)
			if !ok {
				continue
			}
			kept = append(kept, id)
			if strings.Contains(args, r.repoA) || strings.Contains(args, r.repoB) {
				t.Errorf("plan first %v: %s sent arguments naming an excluded repository", planFirst, id)
			}
		}
		slices.Sort(kept)
		if want := []string{"step-14", "step-2", "step-4"}; !slices.Equal(kept, want) {
			t.Errorf("plan first %v: calls with arguments = %q, want %q", planFirst, kept, want)
		}
		var results []string
		for _, lr := range antigravityNamed(got, semconv.TermaToolResultEvent) {
			id, _ := antigravityStr(lr, semconv.GenAIToolCallIDKey)
			results = append(results, id)
		}
		slices.Sort(results)
		if want := []string{"step-2", "step-4"}; !slices.Equal(results, want) {
			t.Errorf("plan first %v: results = %q, want only the reads inside the collected repository", planFirst, results)
		}
		if len(antigravityNamed(got, semconv.TermaAssistantMessageEvent)) != 1 || !antigravityHas(antigravityNamed(got, semconv.TermaUserMessageEvent), semconv.TermaMessageTextKey) {
			t.Errorf("plan first %v: withholding tool content dropped the prompt or the reply", planFirst)
		}
		for _, project := range []string{"project-a", "project-b"} {
			if n := len(antigravityOf(r.logs[project], antigravitySessA)); n != 0 {
				t.Errorf("plan first %v: %s received %d records", planFirst, project, n)
			}
		}
	}
}

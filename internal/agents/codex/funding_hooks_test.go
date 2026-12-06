package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func fundingEnv(t *testing.T) hookrun.Env {
	t.Helper()
	root := hookruntest.InitRepo(t)
	stateDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	sp, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return hookrun.Env{ConfigDir: t.TempDir(), StateDir: stateDir, Now: time.Now(), Cwd: root, Spool: sp, Version: "test", Policy: hookruntest.Admitting(root), Project: "project-a"}
}

func TestCodexStopCapturesRolloutAndDeduplicates(t *testing.T) {
	env := fundingEnv(t)
	id := "funding-session"
	path := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "09", "15", "rollout-day-"+id+".jsonl")
	at := env.Now.UTC().Format(time.RFC3339Nano)
	hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), `{"type":"session_meta","payload":{"id":"funding-session"}}`+"\n"+turnContext("turn-real", env.Cwd)+`{"timestamp":"`+at+`","type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"team","credits":{"has_credits":false,"balance":"0"}}}}`+"\n")
	b, _ := json.Marshal(map[string]any{"session_id": id, "cwd": env.Cwd, "transcript_path": path})
	for range 2 {
		env.Stdin = strings.NewReader(string(b))
		_ = stop(context.Background(), env)
	}
	evs := hookruntest.Spooled(t, env.Spool)
	if len(evs) != 1 || evs[0].Name != semconv.TermaSessionQuotaEvent || evs[0].Attrs[semconv.TermaAccountPlanTypeKey] != "team" || evs[0].Attrs[semconv.TermaObservationTimeKey] != at || evs[0].Attrs[semconv.TermaCreditsPresentKey] != false {
		t.Fatalf("delivered quota: %+v", evs)
	}
}

func TestCodexNotifyCapturesRolloutWithoutTranscriptPath(t *testing.T) {
	env := fundingEnv(t)
	id := "funding-session"
	path := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "09", "17", "rollout-day-"+id+".jsonl")
	at := env.Now.UTC().Format(time.RFC3339Nano)
	hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), `{"type":"session_meta","payload":{"id":"funding-session"}}`+"\n"+turnContext("turn-real", env.Cwd)+
		`{"timestamp":"`+at+`","type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"team","primary":{"used_percent":42}}}}`+"\n")
	payload, _ := json.Marshal(map[string]any{
		"type": "agent-turn-complete", "thread-id": id, "turn-id": "turn-real", "cwd": env.Cwd, "model": "gpt-5.6-sol",
	})
	env.Args = []string{string(payload)}
	if err := notifyHook(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	evs := hookruntest.Spooled(t, env.Spool)
	var quota *spool.Event
	for i := range evs {
		if evs[i].Name == semconv.TermaSessionQuotaEvent {
			quota = &evs[i]
			break
		}
	}
	if quota == nil || quota.Attrs[semconv.TermaAccountPlanTypeKey] != "team" || quota.Attrs[semconv.TermaRateLimitPrimaryUsedPercentKey] != float64(42) {
		t.Fatalf("notify quota: %+v", evs)
	}
}

func TestCodexSequenceCheckpointAfterSpooling(t *testing.T) {
	env := fundingEnv(t)
	path := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "rollout-day-funding-session.jsonl")
	data := `{"type":"session_meta","payload":{"id":"funding-session"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}` + "\n" + turnContext("turn-a", env.Cwd)
	for _, pct := range []string{"98", "100", "100"} {
		data += `{"timestamp":"2026-09-16T10:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"team","primary":{"used_percent":` + pct + `}}}}` + "\n"
	}
	hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), data)
	in := &codexHookInput{SessionID: "funding-session", TranscriptPath: path, Cwd: env.Cwd}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "spool")
	sp, err := hookruntest.OpenSpool(dir)
	if err != nil {
		t.Fatal(err)
	}
	env.Spool = sp
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	captureCodexFunding(context.Background(), env, r, in)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	captureCodexFunding(context.Background(), env, r, in)
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 3 {
		t.Fatalf("%+v", evs)
	}
	seen := map[any]bool{}
	for _, ev := range evs {
		id := ev.Attrs[semconv.TermaObservationIDKey]
		if id == nil || seen[id] || ev.Attrs[semconv.TermaTurnIDKey] != "turn-a" {
			t.Fatal(ev)
		}
		seen[id] = true
	}
	captureCodexFunding(context.Background(), env, r, in)
	if evs := hookruntest.Spooled(t, sp); len(evs) != 0 {
		t.Fatal(evs)
	}
}

func TestCodexFundingResetSpoolsGapMarker(t *testing.T) {
	env := fundingEnv(t)
	path := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "rollout-day-reset-session.jsonl")
	writeRollout := func(extra, pct string) {
		data := `{"type":"session_meta","payload":{"id":"reset-session","extra":"` + extra + `"}}` + "\n" +
			`{"type":"event_msg","payload":{"type":"task_started","turn_id":"turn-a"}}` + "\n" + turnContext("turn-a", env.Cwd) +
			`{"timestamp":"2026-09-16T10:00:00Z","type":"event_msg","payload":{"type":"token_count","rate_limits":{"plan_type":"team","primary":{"used_percent":` + pct + `}}}}` + "\n"
		hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), data)
	}
	in := &codexHookInput{SessionID: "reset-session", TranscriptPath: path, Cwd: env.Cwd}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	writeRollout("v1", "10")
	captureCodexFunding(context.Background(), env, r, in)
	first := hookruntest.Named(hookruntest.Spooled(t, env.Spool), semconv.TermaSessionQuotaEvent)
	if len(first) != 1 || first[0].Attrs[semconv.TermaEvidenceStatusKey] != hookrun.StatusPresent {
		t.Fatalf("first capture = %+v, want 1 present event", first)
	}

	writeRollout("v2", "20")
	captureCodexFunding(context.Background(), env, r, in)
	second := hookruntest.Named(hookruntest.Spooled(t, env.Spool), semconv.TermaSessionQuotaEvent)
	if len(second) != 2 || second[0].Attrs[semconv.TermaEvidenceStatusKey] != "gap" || second[1].Attrs[semconv.TermaEvidenceStatusKey] != hookrun.StatusPresent {
		t.Fatalf("after rollout reset = %+v, want [gap, present]", second)
	}
}

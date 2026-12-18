package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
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

const quotaPayload = `{"session_id":"sess-q","prompt_id":"p1","version":"2.1.272","cwd":"","model":{"id":"claude-haiku-4-5","display_name":"Haiku 4.5"},"fast_mode":false,"cost":{"total_cost_usd":0.0123},"context_window":{"used_percentage":12.5},"rate_limits":{"five_hour":{"used_percentage":3,"resets_at":1789483200},"seven_day":{"used_percentage":38,"resets_at":1789585200}}}`

func statusEnv(t *testing.T, stdin string) (hookrun.Env, *bytes.Buffer, *spool.Spool) {
	stateDir := t.TempDir()
	t.Helper()
	cwd := newRepo(t)
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	var out bytes.Buffer
	return hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: cwd, Policy: hookruntest.Admitting(cwd), Project: hookruntest.ProjectID, Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: os.Stderr, Spool: sp, Version: "test"}, &out, sp
}

func TestStatusLinePassesBytesThroughUnchanged(t *testing.T) {
	in := "\x1b[32mgreen\x1b[0m\nline two\n{\"not\":\"json\""
	env, out, _ := statusEnv(t, in)
	code := statusLine(context.Background(), env, statusLineOptions{Renderer: "cat"})
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !bytes.Equal(out.Bytes(), []byte(in)) {
		t.Fatalf("renderer saw %q, want %q", out.String(), in)
	}
}

func TestStatusLineReturnsRendererExitStatusAndStderr(t *testing.T) {
	env, out, _ := statusEnv(t, quotaPayload)
	var errBuf bytes.Buffer
	env.Stderr = &errBuf
	code := statusLine(context.Background(), env, statusLineOptions{Renderer: "printf drawn; echo oops >&2; exit 3"})
	if code != 3 || out.String() != "drawn" || !strings.Contains(errBuf.String(), "oops") {
		t.Fatalf("code %d out %q err %q", code, out.String(), errBuf.String())
	}
}

func TestStatusLineRendererKeepsOptionsOfItsOwn(t *testing.T) {
	env, out, _ := statusEnv(t, quotaPayload)
	t.Setenv("COLUMNS", "123")
	code := statusLine(context.Background(), env, statusLineOptions{Renderer: `printf "%s %s" "$COLUMNS" "$(pwd)"`})
	if code != 0 || out.String() != "123 "+env.Cwd {
		t.Fatalf("code %d out %q", code, out.String())
	}
}

func TestStatusLineSurvivesARendererThatIgnoresStdinAndAnOversizedPayload(t *testing.T) {
	big := strings.Repeat("x", statusLineMaxInput+4096)
	env, out, sp := statusEnv(t, big)
	code := statusLine(context.Background(), env, statusLineOptions{Renderer: "echo fine"})
	if code != 0 || out.String() != "fine\n" {
		t.Fatalf("code %d out %q", code, out.String())
	}
	if evs := hookruntest.Spooled(t, sp); len(evs) != 0 {
		t.Fatalf("oversized input must not be captured: %d events", len(evs))
	}
	env, out, _ = statusEnv(t, big)
	statusLine(context.Background(), env, statusLineOptions{Renderer: "wc -c | tr -d ' '"})
	if strings.TrimSpace(out.String()) != "1052672" {
		t.Fatalf("renderer got %s bytes", strings.TrimSpace(out.String()))
	}
}

func TestStatusLineCapturesQuotaOncePerChange(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true})
	env.Stdin = strings.NewReader(quotaPayload)
	statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true})
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 1 {
		t.Fatalf("identical payloads must spool once, got %d", len(evs))
	}
	ev := evs[0]
	if ev.Name != semconv.TermaSessionQuotaEvent || ev.SessionID != "sess-q" {
		t.Fatalf("event %+v", ev)
	}
	for k, want := range map[string]any{
		semconv.TermaRateLimitFiveHourUsedPercentKey: 3.0, semconv.TermaRateLimitSevenDayUsedPercentKey: 38.0,
		semconv.TermaRateLimitFiveHourResetsAtKey: 1789483200.0, semconv.GenAIRequestModelKey: "claude-haiku-4-5",
		semconv.GenAIMainAgentNameKey: "claude-code", semconv.TermaEvidenceSourceKey: sourceClaudeStatusline,
	} {
		if got := ev.Attrs[k]; got != want {
			t.Errorf("%s = %v (%T), want %v", k, got, got, want)
		}
	}
	for _, k := range []string{"cwd", "transcript_path", "session_name", "prompt_id", "fast_mode", "session_cost_usd", "claude.version", "time_basis"} {
		if _, ok := ev.Attrs[k]; ok {
			t.Errorf("%s must not be captured", k)
		}
	}

	changed := strings.Replace(quotaPayload, `"used_percentage":38`, `"used_percentage":41`, 1)
	env.Stdin = strings.NewReader(changed)
	statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true})
	if evs := hookruntest.Spooled(t, sp); len(evs) != 1 || evs[0].Attrs[semconv.TermaRateLimitSevenDayUsedPercentKey] != 41.0 {
		t.Fatalf("a changed window must spool again: %+v", evs)
	}

	env.Now = env.Now.Add(hookrun.QuotaHeartbeat + time.Second)
	env.Stdin = strings.NewReader(changed)
	statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true})
	if evs := hookruntest.Spooled(t, sp); len(evs) != 1 {
		t.Fatalf("heartbeat must re-send, got %d", len(evs))
	}
}

func TestStatusLineWithoutWindowsCapturesNothingButStillRenders(t *testing.T) {
	early := `{"session_id":"sess-e","cwd":"","model":{"id":"m"},"cost":{"total_cost_usd":0}}`
	env, out, sp := statusEnv(t, early)
	statusLine(context.Background(), env, statusLineOptions{Renderer: "cat"})
	if out.String() != early {
		t.Fatalf("render %q", out.String())
	}
	if evs := hookruntest.Spooled(t, sp); len(evs) != 0 {
		t.Fatalf("no windows must spool nothing: %+v", evs)
	}
	env, out, sp = statusEnv(t, "{oops")
	if code := statusLine(context.Background(), env, statusLineOptions{Renderer: "cat"}); code != 0 || out.String() != "{oops" {
		t.Fatalf("code %d out %q", code, out.String())
	}
	if evs := hookruntest.Spooled(t, sp); len(evs) != 0 {
		t.Fatal("malformed input must not spool")
	}
}

func TestStatusLineIndicatorPrefixesTheFirstLineOnly(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	in := "\x1b[32mone\x1b[0m\ntwo"
	env, out, _ := statusEnv(t, in)
	statusLine(context.Background(), env, statusLineOptions{Renderer: "cat", Indicator: true})
	if got := out.String(); got != "t "+in {
		t.Fatalf("indicator output %q", got)
	}
	env, out, _ = statusEnv(t, in)
	statusLine(context.Background(), env, statusLineOptions{Renderer: "true", Indicator: true})
	if out.String() != "" {
		t.Fatalf("empty rendering %q", out.String())
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	env, out, _ = statusEnv(t, quotaPayload)
	statusLine(context.Background(), env, statusLineOptions{Renderer: "printf custom", Indicator: true})
	if got := out.String(); got != "\x1b[38;2;167;139;250mt\x1b[0m custom" {
		t.Fatalf("coloured mark %q", got)
	}
	env, _, _ = statusEnv(t, quotaPayload)
	if code := statusLine(context.Background(), env, statusLineOptions{Renderer: "exit 4", Indicator: true}); code != 4 {
		t.Fatalf("exit %d", code)
	}
}

func TestStatusLineWithoutRendererIsSilentButCaptures(t *testing.T) {
	for _, renderer := range []string{"", "  ", "terma hook statusline"} {
		t.Run(renderer, func(t *testing.T) {
			env, out, sp := statusEnv(t, quotaPayload)
			captured := 0
			code := statusLine(context.Background(), env, statusLineOptions{Renderer: renderer, Indicator: true, OnCapture: func() { captured++ }})
			if code != 0 || out.Len() != 0 {
				t.Fatalf("code=%d output=%q", code, out.String())
			}
			if evs := hookruntest.Spooled(t, sp); len(evs) != 1 || captured != 1 {
				t.Fatalf("events=%+v callbacks=%d", evs, captured)
			}
		})
	}
}

func TestStatusLineStampsProjectFromRepository(t *testing.T) {
	root := newRepo(t)
	cwd := filepath.Join(root, "nested")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	in := func(dir string) string {
		return strings.Replace(quotaPayload, `"cwd":""`, `"cwd":`+string(mustJSON(dir)), 1)
	}
	env, _, sp := statusEnv(t, in(cwd))
	env.Project, env.Policy = "proj_sl", hookruntest.Admitting(root)
	statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true})
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 1 || evs[0].Attrs[hookrun.AttrProjectID] != "proj_sl" {
		t.Fatalf("project: %+v", evs)
	}
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	for _, tc := range []struct{ dir, entry string }{{cwd, "github.com/acme/elsewhere"}, {outside, "github.com/acme/" + filepath.Base(outside)}} {
		env.Stdin, env.Policy.Repositories = strings.NewReader(in(tc.dir)), []string{tc.entry}
		env.Now = env.Now.Add(time.Hour)
		statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true})
		if evs := hookruntest.Spooled(t, sp); len(evs) != 0 {
			t.Fatalf("%s under %s recorded %+v", tc.dir, tc.entry, evs)
		}
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func TestStatusLineCapturesResetChangesOnly(t *testing.T) {
	for _, change := range []struct {
		name, from, to string
		want           int
	}{
		{"window rollover", `"resets_at":1789483200`, `"resets_at":1789501200`, 2},
		{"new prompt", `"prompt_id":"p1"`, `"prompt_id":"p2"`, 1},
		{"running cost", `"total_cost_usd":0.0123`, `"total_cost_usd":0.0246`, 1},
	} {
		t.Run(change.name, func(t *testing.T) {
			env, _, sp := statusEnv(t, quotaPayload)
			statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true})
			changed := strings.Replace(quotaPayload, change.from, change.to, 1)
			for range 2 {
				env.Stdin = strings.NewReader(changed)
				env.Now = env.Now.Add(time.Second)
				statusLine(context.Background(), env, statusLineOptions{CaptureOnly: true})
			}
			if evs := hookruntest.Spooled(t, sp); len(evs) != change.want {
				t.Fatalf("want %d snapshots, got %+v", change.want, evs)
			}
		})
	}
}

func TestStatusLineDeliveryCallbackOnlyAfterCapture(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	calls := 0
	opts := statusLineOptions{CaptureOnly: true, OnCapture: func() {
		calls++
		if n, _, _ := sp.Pending(); n == 0 {
			t.Fatal("delivery started before append")
		}
	}}
	disabled := env
	disabled.Spool = nil
	statusLine(context.Background(), disabled, opts)
	env.Stdin = strings.NewReader(quotaPayload)
	statusLine(context.Background(), env, opts)
	env.Stdin = strings.NewReader(quotaPayload)
	statusLine(context.Background(), env, opts)
	if calls != 1 {
		t.Fatalf("want one queued-snapshot callback, got %d", calls)
	}
}

func TestClaudeQuotaSequenceAndUnavailableTransition(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	if !captureQuota(env, &p) {
		t.Fatal("first observation missing")
	}
	if captureQuota(env, &p) {
		t.Fatal("duplicate redraw captured")
	}
	w := p.RateLimits["five_hour"]
	pct := 100.0
	w.UsedPercentage = &pct
	p.RateLimits["five_hour"] = w
	if !captureQuota(env, &p) {
		t.Fatal("within-prompt change missing")
	}
	p.RateLimits = nil
	if !captureQuota(env, &p) {
		t.Fatal("unavailable transition missing")
	}
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 3 {
		t.Fatal(evs)
	}
	stream := evs[0].Attrs[semconv.TermaObservationStreamKey]
	for i, ev := range evs {
		if ev.Attrs[semconv.TermaObservationSequenceKey] != float64(i+1) || ev.Attrs[semconv.TermaObservationStreamKey] != stream || ev.Attrs[semconv.TermaObservationIDKey] == nil {
			t.Fatal(ev)
		}
		if _, ok := ev.Attrs[semconv.TermaObservationTimeKey]; ok {
			t.Fatal("invented provider timestamp")
		}
	}
	if evs[2].Attrs[semconv.TermaEvidenceStatusKey] != "unavailable" {
		t.Fatal(evs[2])
	}
}

func claudeConfigDir(t *testing.T, accountUUID string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_OAUTH_TOKEN"} {
		t.Setenv(k, "")
	}
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(`{"oauthAccount":{"accountUuid":"`+accountUUID+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeQuotaCarriesAccountID(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	claudeConfigDir(t, "account-q")
	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	if !captureQuota(env, &p) {
		t.Fatal("observation missing")
	}
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 1 || evs[0].Attrs[semconv.TermaAccountIDKey] != "account-q" {
		t.Fatalf("quota record: %+v", evs)
	}
	if _, ok := evs[0].Attrs[semconv.TermaAccountOrganizationIDKey]; ok {
		t.Fatalf("organization_id invented for a login that names none: %+v", evs[0].Attrs)
	}
}

func TestClaudeQuotaCarriesOrganizationID(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	claudeConfigDir(t, "unused")
	writeRealClaudeAccount(t)
	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	if !captureQuota(env, &p) {
		t.Fatal("observation missing")
	}
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 1 || evs[0].Attrs[semconv.TermaAccountIDKey] != realClaudeAccountID || evs[0].Attrs[semconv.TermaAccountOrganizationIDKey] != realClaudeOrganizationID {
		t.Fatalf("quota record: %+v", evs)
	}
}

func TestClaudeQuotaOmitsAccountIDUnderOverrideCredential(t *testing.T) {
	for _, override := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
		t.Run(override, func(t *testing.T) {
			env, _, sp := statusEnv(t, quotaPayload)
			claudeConfigDir(t, "unused")
			writeRealClaudeAccount(t)
			t.Setenv(override, "1")
			var p statusLinePayload
			if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
				t.Fatal(err)
			}
			if !captureQuota(env, &p) {
				t.Fatal("observation missing")
			}
			evs := hookruntest.Spooled(t, sp)
			if len(evs) != 1 {
				t.Fatalf("quota record: %+v", evs)
			}
			for _, k := range []string{semconv.TermaAccountIDKey, semconv.TermaAccountOrganizationIDKey} {
				if _, ok := evs[0].Attrs[k]; ok {
					t.Fatalf("%s stamped under override credential: %+v", k, evs[0].Attrs)
				}
			}
		})
	}
}

func TestClaudeQuotaAccountSwitchEmitsNewObservation(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	claudeConfigDir(t, "account-1")
	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	p.TranscriptPath = filepath.Join(t.TempDir(), "sess-q.jsonl")
	if !captureQuota(env, &p) {
		t.Fatal("first observation missing")
	}
	if captureQuota(env, &p) {
		t.Fatal("identical redraw captured")
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json"), []byte(`{"oauthAccount":{"accountUuid":"account-2"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if captureQuota(env, &p) {
		t.Fatalf("another session's login relabelled this one: %+v", hookruntest.Spooled(t, sp))
	}
	appendLogin(t, p.TranscriptPath, p.SessionID, env.Now.Add(time.Second))
	if !captureQuota(env, &p) {
		t.Fatal("account switch not captured")
	}
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 2 || evs[0].Attrs[semconv.TermaAccountIDKey] != "account-1" || evs[1].Attrs[semconv.TermaAccountIDKey] != "account-2" {
		t.Fatalf("account switch observations: %+v", evs)
	}
}

func TestClaudeQuotaSiblingSessionFollowsLoginOnBucketShift(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	claudeConfigDir(t, "account-1")
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	writeAccount := func(id string) {
		t.Helper()
		hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"`+id+`"}}`)
	}
	setWindow := func(p *statusLinePayload, name string, pct float64, reset int64) {
		w := p.RateLimits[name]
		w.UsedPercentage = &pct
		w.ResetsAt = &reset
		p.RateLimits[name] = w
	}

	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	p.TranscriptPath = filepath.Join(t.TempDir(), "sibling.jsonl")
	setWindow(&p, "five_hour", 4, 1796819400)
	setWindow(&p, "seven_day", 87, 1796929200)
	if !captureQuota(env, &p) {
		t.Fatal("initial observation missing")
	}

	writeAccount("account-2")
	env.Now = env.Now.Add(hookrun.QuotaHeartbeat + time.Second)
	if !captureQuota(env, &p) {
		t.Fatal("idle heartbeat missing")
	}

	env.Now = env.Now.Add(time.Second)
	setWindow(&p, "five_hour", 5, 1796819401)
	if !captureQuota(env, &p) {
		t.Fatal("in-flight monotonic tick missing")
	}

	env.Now = env.Now.Add(time.Second)
	delete(p.RateLimits, "five_hour")
	if !captureQuota(env, &p) {
		t.Fatal("expired window drop missing")
	}

	env.Now = env.Now.Add(time.Second)
	setWindow(&p, "five_hour", 8, 1796821800)
	setWindow(&p, "seven_day", 56, 1796839200)
	if !captureQuota(env, &p) {
		t.Fatal("shifted bucket observation missing")
	}

	writeAccount("account-1")
	env.Now = env.Now.Add(hookrun.QuotaHeartbeat + time.Second)
	if !captureQuota(env, &p) {
		t.Fatal("post-switch heartbeat missing")
	}

	evs := hookruntest.Spooled(t, sp)
	want := []string{"account-1", "account-1", "account-1", "account-1", "account-2", "account-2"}
	if len(evs) != len(want) {
		t.Fatalf("got %d events, want %d: %+v", len(evs), len(want), evs)
	}
	for i, w := range want {
		if got := evs[i].Attrs[semconv.TermaAccountIDKey]; got != w {
			t.Errorf("event[%d] account = %v, want %q", i, got, w)
		}
	}
	f, _ := sessionFunding(env, env.Cwd, p.SessionID, p.TranscriptPath, pinKeep)
	if id, _ := f.accountID(); id != "account-2" {
		t.Fatalf("persisted pin = %q, want account-2", id)
	}
}

func TestClaudeQuotaFirstObservationFollowsLatestLoginAfterIdleStart(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	claudeConfigDir(t, "account-1")
	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	sessionFunding(env, env.Cwd, p.SessionID, "", pinReplace)
	hookruntest.WriteFile(t, os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json", `{"oauthAccount":{"accountUuid":"account-2"}}`)
	if !captureQuota(env, &p) {
		t.Fatal("first quota observation missing")
	}
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 1 || evs[0].Attrs[semconv.TermaAccountIDKey] != "account-2" {
		t.Fatalf("got %+v, want account-2", evs)
	}
}

func TestClaudeQuotaRepinGuardsContentionUnavailableCorruptAndRetention(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	claudeConfigDir(t, "account-1")
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	writeAccount := func(raw string) {
		t.Helper()
		hookruntest.WriteFile(t, configDir, ".claude.json", raw)
	}
	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	setWindow := func(name string, pct float64, reset int64) {
		w := p.RateLimits[name]
		w.UsedPercentage = &pct
		w.ResetsAt = &reset
		p.RateLimits[name] = w
	}

	fiveReset := int64(1796819400)
	sevenReset := int64(1796929200)
	env.Now = time.Unix(fiveReset-3600, 0).UTC()
	setWindow("five_hour", 4, fiveReset)
	setWindow("seven_day", 87, sevenReset)
	if !captureQuota(env, &p) {
		t.Fatal("initial observation missing")
	}

	writeAccount(`{"oauthAccount":{"accountUuid":"account-2"}}`)
	env.Now = time.Unix(fiveReset+60, 0).UTC()
	setWindow("five_hour", 2, fiveReset+5*3600)
	setWindow("seven_day", 88, sevenReset)
	if !captureQuota(env, &p) {
		t.Fatal("rollover observation missing")
	}

	saved := p.RateLimits
	p.RateLimits = nil
	env.Now = env.Now.Add(time.Minute)
	if !captureQuota(env, &p) {
		t.Fatal("unavailable observation missing")
	}
	p.RateLimits = saved
	env.Now = env.Now.Add(time.Minute)
	if !captureQuota(env, &p) {
		t.Fatal("restored observation missing")
	}

	statePath := quotaStatePath(env.StateDir, p.SessionID)
	threeDaysAgo := env.Now.Add(-72 * time.Hour)
	if err := os.Chtimes(statePath, threeDaysAgo, threeDaysAgo); err != nil {
		t.Fatal(err)
	}
	other := p
	other.SessionID = "sess-other"
	if !captureQuota(env, &other) {
		t.Fatal("other session observation missing")
	}
	expired := filepath.Join(filepath.Dir(statePath), "expired.json")
	if err := os.WriteFile(expired, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	pastRetention := env.Now.Add(-spool.MaxAge - time.Hour)
	if err := os.Chtimes(expired, pastRetention, pastRetention); err != nil {
		t.Fatal(err)
	}
	windowSize := int64(200000)
	other.ContextWindow.ContextWindowSize = &windowSize
	if !captureContextObservation(env, &other) {
		t.Fatal("other session context observation missing")
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("72h-old quota state was pruned: %v", err)
	}
	if _, err := os.Stat(expired); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expired quota state was not pruned by context write: %v", err)
	}

	if err := os.WriteFile(statePath, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	env.Now = env.Now.Add(hookrun.QuotaHeartbeat + time.Second)
	if !captureQuota(env, &p) {
		t.Fatal("post-corrupt observation missing")
	}

	pinPath := filepath.Join(env.StateDir, claudeAccountStateDir, hookrun.EvidenceID(p.SessionID)+".json")
	unlock, err := hookrun.LockEvidence(pinPath + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	env.Now = env.Now.Add(time.Minute)
	setWindow("five_hour", 10, fiveReset+9*3600)
	setWindow("seven_day", 40, sevenReset-24*3600)
	if captureQuota(env, &p) {
		unlock()
		t.Fatal("contended pinFollow emitted and advanced state")
	}
	unlock()

	writeAccount(`{bad`)
	env.Now = env.Now.Add(time.Minute)
	if captureQuota(env, &p) {
		t.Fatal("malformed .claude.json emitted and advanced state")
	}

	writeAccount(`{"oauthAccount":{"accountUuid":"account-2","organizationUuid":"org-1"}}`)
	env.Now = env.Now.Add(time.Minute)
	if !captureQuota(env, &p) {
		t.Fatal("retry after contention missing")
	}

	writeAccount(`{"oauthAccount":{"accountUuid":"account-2","organizationUuid":"org-2"}}`)
	env.Now = env.Now.Add(time.Minute)
	setWindow("seven_day", 12, sevenReset-48*3600)
	if !captureQuota(env, &p) {
		t.Fatal("org-only switch observation missing")
	}

	beforeState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	writeAccount(`{"oauthAccount":{"accountUuid":"account-3"}}`)
	setWindow("seven_day", 15, sevenReset-72*3600)
	staleEnv := env
	staleEnv.Now = env.Now.Add(-30 * time.Second)
	if captureQuota(staleEnv, &p) {
		t.Fatal("stale-clock pinFollow emitted and advanced state")
	}
	afterState, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeState, afterState) {
		t.Fatalf("stale-clock pinFollow mutated quota state: got %s, want %s", afterState, beforeState)
	}
	env.Now = env.Now.Add(time.Minute)
	if !captureQuota(env, &p) {
		t.Fatal("post-stale observation missing")
	}

	evs := hookruntest.Spooled(t, sp)
	var gotAccounts []string
	var orgs []any
	for _, ev := range evs {
		if ev.SessionID != p.SessionID {
			continue
		}
		gotAccounts = append(gotAccounts, ev.Attrs[semconv.TermaAccountIDKey].(string))
		orgs = append(orgs, ev.Attrs[semconv.TermaAccountOrganizationIDKey])
	}
	want := []string{"account-1", "account-1", "account-1", "account-1", "account-1", "account-2", "account-2", "account-3"}
	if len(gotAccounts) != len(want) {
		t.Fatalf("got %d events %v, want %v", len(gotAccounts), gotAccounts, want)
	}
	for i, w := range want {
		if gotAccounts[i] != w {
			t.Errorf("event[%d] account = %q, want %q", i, gotAccounts[i], w)
		}
	}
	if orgs[6] != "org-2" {
		t.Fatalf("org-only switch org = %v, want org-2", orgs[6])
	}
}

func TestQuotaShiftedBucketEdgeCases(t *testing.T) {
	now := time.Unix(900, 0).UTC()
	prev := quotaState{
		Quota:  map[string]float64{"five_hour": 10},
		Resets: map[string]int64{"five_hour": 1000},
	}
	dual := quotaState{
		Quota:  map[string]float64{"five_hour": 10, "seven_day": 50},
		Resets: map[string]int64{"five_hour": 1000, "seven_day": 100000},
	}
	cases := []struct {
		name   string
		state  quotaState
		now    time.Time
		quota  map[string]float64
		resets map[string]int64
		want   bool
	}{
		{name: "empty", state: prev, now: now, want: false},
		{name: "empty baseline", state: quotaState{}, now: now, quota: map[string]float64{"five_hour": 10}, want: false},
		{name: "unchanged", state: prev, now: now, quota: map[string]float64{"five_hour": 10}, resets: map[string]int64{"five_hour": 1000}, want: false},
		{name: "monotonic within jitter", state: prev, now: now, quota: map[string]float64{"five_hour": 12}, resets: map[string]int64{"five_hour": 1002}, want: false},
		{name: "reset beyond jitter", state: prev, now: now, quota: map[string]float64{"five_hour": 10}, resets: map[string]int64{"five_hour": 1003}, want: true},
		{name: "usage decreased", state: prev, now: now, quota: map[string]float64{"five_hour": 9}, resets: map[string]int64{"five_hour": 1000}, want: true},
		{name: "disjoint window", state: prev, now: now, quota: map[string]float64{"seven_day": 20}, resets: map[string]int64{"seven_day": 5000}, want: true},
		{name: "five_hour rollover with anchored seven_day", state: dual, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1, "seven_day": 51}, resets: map[string]int64{"five_hour": 1000 + 5*3600, "seven_day": 100001}, want: false},
		{name: "five_hour jump before reset", state: dual, now: time.Unix(900, 0).UTC(), quota: map[string]float64{"five_hour": 1, "seven_day": 51}, resets: map[string]int64{"five_hour": 1000 + 5*3600, "seven_day": 100000}, want: true},
		{name: "five_hour short shift", state: dual, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1, "seven_day": 51}, resets: map[string]int64{"five_hour": 1000 + 3600, "seven_day": 100000}, want: true},
		{name: "five_hour rollover with shifted seven_day", state: dual, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1, "seven_day": 51}, resets: map[string]int64{"five_hour": 1000 + 5*3600, "seven_day": 100010}, want: true},
		{name: "five_hour rollover with seven_day drop", state: dual, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1, "seven_day": 49}, resets: map[string]int64{"five_hour": 1000 + 5*3600, "seven_day": 100000}, want: true},
		{name: "five_hour rollover min int64 reset", state: quotaState{Quota: map[string]float64{"five_hour": 10, "seven_day": 50}, Resets: map[string]int64{"five_hour": math.MinInt64, "seven_day": 100000}}, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1, "seven_day": 51}, resets: map[string]int64{"five_hour": math.MinInt64 + 5*3600, "seven_day": 100000}, want: false},
		{name: "five_hour rollover max int64 reset", state: quotaState{Quota: map[string]float64{"five_hour": 10, "seven_day": 50}, Resets: map[string]int64{"five_hour": math.MaxInt64 - 5*3600, "seven_day": 100000}}, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1, "seven_day": 51}, resets: map[string]int64{"five_hour": math.MaxInt64, "seven_day": 100000}, want: true},
		{name: "five_hour-only rollover at expiry", state: prev, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1}, resets: map[string]int64{"five_hour": 1000 + 5*3600}, want: false},
		{name: "five_hour-only rollover within jitter", state: prev, now: time.Unix(998, 0).UTC(), quota: map[string]float64{"five_hour": 1}, resets: map[string]int64{"five_hour": 1000 + 5*3600 - 2}, want: false},
		{name: "five_hour-only jump before expiry", state: prev, now: time.Unix(900, 0).UTC(), quota: map[string]float64{"five_hour": 1}, resets: map[string]int64{"five_hour": 1000 + 5*3600}, want: true},
		{name: "five_hour-only short shift at expiry", state: prev, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1}, resets: map[string]int64{"five_hour": 1000 + 3600}, want: true},
		{name: "five_hour-only rollover after dual baseline", state: dual, now: time.Unix(1000, 0).UTC(), quota: map[string]float64{"five_hour": 1}, resets: map[string]int64{"five_hour": 1000 + 5*3600}, want: false},
	}
	for _, tc := range cases {
		if got := quotaShiftedBucket(tc.state, tc.quota, tc.resets, tc.now); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := resetDeltaSeconds(math.MaxInt64, math.MinInt64); got != math.MaxUint64 {
		t.Errorf("resetDeltaSeconds max span = %d, want %d", got, uint64(math.MaxUint64))
	}
}

func TestClaudeQuotaPendingShiftPartialWindowsAndFiveHourOnlyRollover(t *testing.T) {
	newPayload := func(t *testing.T) statusLinePayload {
		t.Helper()
		var p statusLinePayload
		if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	setWindow := func(p *statusLinePayload, name string, pct float64, reset int64) {
		w := p.RateLimits[name]
		w.UsedPercentage = &pct
		w.ResetsAt = &reset
		p.RateLimits[name] = w
	}
	accounts := func(t *testing.T, sp *spool.Spool) []string {
		t.Helper()
		var got []string
		for _, ev := range hookruntest.Spooled(t, sp) {
			id, _ := ev.Attrs[semconv.TermaAccountIDKey].(string)
			got = append(got, id)
		}
		return got
	}
	checkAccounts := func(t *testing.T, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %d events %v, want %v", len(got), got, want)
		}
		for i, w := range want {
			if got[i] != w {
				t.Errorf("event[%d] = %q, want %q", i, got[i], w)
			}
		}
	}

	fiveReset := int64(1796819400)
	sevenReset := int64(1796929200)

	t.Run("missing account keeps shift pending until new account appears", func(t *testing.T) {
		env, _, sp := statusEnv(t, quotaPayload)
		claudeConfigDir(t, "account-1")
		configDir := os.Getenv("CLAUDE_CONFIG_DIR")
		p := newPayload(t)
		env.Now = time.Unix(fiveReset-3600, 0).UTC()
		setWindow(&p, "five_hour", 10, fiveReset)
		setWindow(&p, "seven_day", 50, sevenReset)
		if !captureQuota(env, &p) {
			t.Fatal("initial observation missing")
		}
		hookruntest.WriteFile(t, configDir, ".claude.json", `{}`)
		setWindow(&p, "five_hour", 2, fiveReset+3600)
		setWindow(&p, "seven_day", 20, sevenReset+24*3600)
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("missing-account shift observation missing")
		}
		hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-2"}}`)
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("pending-shift recovery observation missing")
		}
		checkAccounts(t, accounts(t, sp), []string{"account-1", "account-1", "account-2"})
	})

	t.Run("pending shift clears on same account without duplicate emit", func(t *testing.T) {
		env, _, sp := statusEnv(t, quotaPayload)
		claudeConfigDir(t, "account-1")
		configDir := os.Getenv("CLAUDE_CONFIG_DIR")
		p := newPayload(t)
		env.Now = time.Unix(fiveReset-3600, 0).UTC()
		setWindow(&p, "five_hour", 10, fiveReset)
		setWindow(&p, "seven_day", 50, sevenReset)
		if !captureQuota(env, &p) {
			t.Fatal("initial observation missing")
		}
		hookruntest.WriteFile(t, configDir, ".claude.json", `{}`)
		setWindow(&p, "seven_day", 2, sevenReset+7*24*3600)
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("shift observation missing")
		}
		hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-1"}}`)
		env.Now = env.Now.Add(time.Minute)
		if captureQuota(env, &p) {
			t.Fatal("clearing pending shift emitted duplicate event")
		}
		st, _ := readQuotaState(quotaStatePath(env.StateDir, p.SessionID))
		if st == nil || st.PendingShift {
			t.Fatalf("pending shift was not cleared: %+v", st)
		}
		hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-2"}}`)
		env.Now = env.Now.Add(hookrun.QuotaHeartbeat + time.Second)
		if !captureQuota(env, &p) {
			t.Fatal("heartbeat observation missing")
		}
		checkAccounts(t, accounts(t, sp), []string{"account-1", "account-1", "account-1"})
	})

	t.Run("override credential and unavailable gap preserve pending shift", func(t *testing.T) {
		env, _, sp := statusEnv(t, quotaPayload)
		claudeConfigDir(t, "account-1")
		configDir := os.Getenv("CLAUDE_CONFIG_DIR")
		p := newPayload(t)
		env.Now = time.Unix(fiveReset-3600, 0).UTC()
		setWindow(&p, "five_hour", 10, fiveReset)
		setWindow(&p, "seven_day", 50, sevenReset)
		if !captureQuota(env, &p) {
			t.Fatal("initial observation missing")
		}
		t.Setenv("ANTHROPIC_API_KEY", "sk-test")
		hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-2"}}`)
		setWindow(&p, "five_hour", 2, fiveReset+3600)
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("override shift observation missing")
		}
		saved := p.RateLimits
		p.RateLimits = nil
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("unavailable observation missing")
		}
		t.Setenv("ANTHROPIC_API_KEY", "")
		p.RateLimits = saved
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("post-override recovery missing")
		}
		checkAccounts(t, accounts(t, sp), []string{"account-1", "", "", "account-2"})
	})

	t.Run("partial windows keep per-window baseline", func(t *testing.T) {
		env, _, sp := statusEnv(t, quotaPayload)
		claudeConfigDir(t, "account-1")
		configDir := os.Getenv("CLAUDE_CONFIG_DIR")
		p := newPayload(t)
		env.Now = time.Unix(fiveReset-3600, 0).UTC()
		setWindow(&p, "five_hour", 10, fiveReset)
		setWindow(&p, "seven_day", 50, sevenReset)
		if !captureQuota(env, &p) {
			t.Fatal("initial observation missing")
		}
		hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-2"}}`)
		delete(p.RateLimits, "five_hour")
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("weekly-only observation missing")
		}
		delete(p.RateLimits, "seven_day")
		setWindow(&p, "five_hour", 10, fiveReset)
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("five-hour-only observation missing")
		}
		delete(p.RateLimits, "five_hour")
		setWindow(&p, "seven_day", 50, sevenReset)
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("second weekly-only observation missing")
		}
		setWindow(&p, "five_hour", 2, fiveReset+3600)
		env.Now = env.Now.Add(time.Minute)
		if !captureQuota(env, &p) {
			t.Fatal("returning changed five-hour observation missing")
		}
		checkAccounts(t, accounts(t, sp), []string{"account-1", "account-1", "account-1", "account-1", "account-2"})
	})

	t.Run("five_hour-only rollover after expiry keeps pin", func(t *testing.T) {
		env, _, sp := statusEnv(t, quotaPayload)
		claudeConfigDir(t, "account-1")
		configDir := os.Getenv("CLAUDE_CONFIG_DIR")
		p := newPayload(t)
		delete(p.RateLimits, "seven_day")
		env.Now = time.Unix(fiveReset-100, 0).UTC()
		setWindow(&p, "five_hour", 10, fiveReset)
		if !captureQuota(env, &p) {
			t.Fatal("initial observation missing")
		}
		hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-2"}}`)
		env.Now = time.Unix(fiveReset+10, 0).UTC()
		setWindow(&p, "five_hour", 1, fiveReset+5*3600)
		if !captureQuota(env, &p) {
			t.Fatal("rollover observation missing")
		}
		checkAccounts(t, accounts(t, sp), []string{"account-1", "account-1"})
	})
}

func TestClaudeQuotaUnavailablePreservesBaselineAndReadError(t *testing.T) {
	dirAsState := t.TempDir()
	if got, absent := readQuotaState(dirAsState); got != nil || absent {
		t.Fatalf("readQuotaState(dir) = %v, %v; want nil, false", got, absent)
	}

	env, _, sp := statusEnv(t, quotaPayload)
	claudeConfigDir(t, "account-1")
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	if !captureQuota(env, &p) {
		t.Fatal("initial observation missing")
	}
	saved := p.RateLimits
	p.RateLimits = nil
	env.Now = env.Now.Add(time.Minute)
	if !captureQuota(env, &p) {
		t.Fatal("first unavailable observation missing")
	}
	env.Now = env.Now.Add(hookrun.QuotaHeartbeat + time.Second)
	if !captureQuota(env, &p) {
		t.Fatal("second unavailable heartbeat missing")
	}
	hookruntest.WriteFile(t, configDir, ".claude.json", `{"oauthAccount":{"accountUuid":"account-2"}}`)
	p.RateLimits = saved
	five := p.RateLimits["five_hour"]
	shiftedReset := *five.ResetsAt + 3600
	shiftedPct := 1.0
	five.ResetsAt = &shiftedReset
	five.UsedPercentage = &shiftedPct
	p.RateLimits["five_hour"] = five
	env.Now = env.Now.Add(time.Minute)
	if !captureQuota(env, &p) {
		t.Fatal("post-unavailable shifted observation missing")
	}
	evs := hookruntest.Spooled(t, sp)
	want := []string{"account-1", "account-1", "account-1", "account-2"}
	if len(evs) != len(want) {
		t.Fatalf("got %d events %+v, want %d", len(evs), evs, len(want))
	}
	for i, w := range want {
		if got := evs[i].Attrs[semconv.TermaAccountIDKey]; got != w {
			t.Errorf("event[%d] account = %v, want %q", i, got, w)
		}
	}
}

func TestClaudeQuotaOrganizationSwitchEmitsNewObservation(t *testing.T) {
	env, _, sp := statusEnv(t, quotaPayload)
	claudeConfigDir(t, "unused")
	login := func(org string) {
		t.Helper()
		body := `{"oauthAccount":{"accountUuid":"account-1","organizationUuid":"` + org + `"}}`
		if err := os.WriteFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	login("org-project")
	var p statusLinePayload
	if err := json.Unmarshal([]byte(quotaPayload), &p); err != nil {
		t.Fatal(err)
	}
	p.TranscriptPath = filepath.Join(t.TempDir(), "sess-q.jsonl")
	if !captureQuota(env, &p) {
		t.Fatal("first observation missing")
	}
	if captureQuota(env, &p) {
		t.Fatal("identical redraw captured")
	}
	login("org-personal")
	appendLogin(t, p.TranscriptPath, p.SessionID, env.Now.Add(time.Second))
	if !captureQuota(env, &p) {
		t.Fatal("organization switch not captured")
	}
	evs := hookruntest.Spooled(t, sp)
	if len(evs) != 2 || evs[0].Attrs[semconv.TermaAccountOrganizationIDKey] != "org-project" || evs[1].Attrs[semconv.TermaAccountOrganizationIDKey] != "org-personal" ||
		evs[1].Attrs[semconv.TermaAccountIDKey] != "account-1" {
		t.Fatalf("organization switch observations: %+v", evs)
	}
}

func TestStatusLineTimeoutConfiguration(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 30 * time.Second},
		{"invalid", 30 * time.Second},
		{"0", 30 * time.Second},
		{"-1s", 30 * time.Second},
		{"2m", 2 * time.Minute},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("TERMA_STATUSLINE_TIMEOUT", tc.value)
			if got := statusLineRendererTimeout(0); got != tc.want {
				t.Fatalf("timeout=%s want=%s", got, tc.want)
			}
			if got := statusLineRendererTimeout(time.Second); got != time.Second {
				t.Fatalf("explicit override ignored: %s", got)
			}
		})
	}
}

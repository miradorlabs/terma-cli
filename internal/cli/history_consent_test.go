package cli

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	agySecret       = "AGY_REPLY_SECRET"
	codexSecret     = "CODEX_REPLY_SECRET"
	ompSecret       = "OMP_TITLE_SECRET"
	ompNativeSecret = "OMP_PROMPT_SECRET"
	claudeNative    = "claude prompt repo a"
	codexNative     = "codex prompt repo b"
	grokSecretA     = "GROK_PROMPT_SECRET_A"
	grokSecretB     = "GROK_PROMPT_SECRET_B"
	copilotSecretA  = "COPILOT_PROMPT_SECRET_A"
	copilotSecretB  = "COPILOT_PROMPT_SECRET_B"
	museSecretA     = "MUSE_PROMPT_SECRET_A"
	museSecretB     = "MUSE_PROMPT_SECRET_B"
	opencodeSecretA = "OPENCODE_PROMPT_SECRET_A"
	opencodeSecretB = "OPENCODE_PROMPT_SECRET_B"
)

func agentContentSessions(t *testing.T, fx *historyFixture) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("T3CODE_HOME", filepath.Join(home, ".t3"))
	t.Setenv("GROK_HOME", filepath.Join(home, ".grok"))
	t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("OPENCODE_DB", "")
	old := time.Now().UTC().Add(-4 * time.Hour)
	stamp := old.Format(time.RFC3339)

	f, err := os.OpenFile(fx.cxPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"timestamp":"` + old.Add(4*time.Second).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","role":"assistant","id":"msg_cx_1","content":[{"type":"output_text","text":"` + codexSecret + `"}]}}` + "\n")
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(fx.cxPath, old, old)

	ompDir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", ompDir)
	ompPath := filepath.Join(ompDir, "sessions", "--repo-a--", "2026-11-20T10-00-00-000Z_omp-sess.jsonl")
	writeAged(t, ompPath, old,
		`{"type":"title","title":"`+ompSecret+`","updatedAt":"`+stamp+`"}`,
		`{"type":"session","version":3,"id":"omp-sess","timestamp":"`+stamp+`","cwd":`+jsonQuote(fx.repoA)+`}`,
		`{"type":"message","id":"u1","timestamp":"`+stamp+`","message":{"role":"user","content":"`+ompNativeSecret+`","timestamp":`+strconv.FormatInt(old.UnixMilli(), 10)+`}}`,
		`{"type":"message","id":"a1","timestamp":"`+stamp+`","message":{"role":"assistant","provider":"anthropic","model":"claude-sonnet-4-6","stopReason":"stop","duration":500,"timestamp":`+strconv.FormatInt(old.UnixMilli(), 10)+`,"usage":{"input":10,"output":20},"content":[{"type":"text","text":"made-up reply"}]}}`)

	id := "a1a1a1a1-0000-4000-8000-0000000000aa"
	appData := filepath.Join(home, ".gemini", "antigravity-cli")
	writeAged(t, filepath.Join(appData, "brain", id, ".system_generated", "logs", "transcript_full.jsonl"), old,
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"`+stamp+`","content":"made-up prompt"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"`+stamp+`","model":"gemini-3.8-flash-low","content":"`+agySecret+`"}`)
	var ws, repo, summary, meta, entry, all []byte
	repo = protowire.AppendTag(repo, 2, protowire.BytesType)
	repo = protowire.AppendString(repo, "https://github.com/acme/repo-a.git")
	ws = protowire.AppendTag(ws, 1, protowire.BytesType)
	ws = protowire.AppendString(ws, "file://"+filepath.ToSlash(fx.repoA))
	ws = protowire.AppendTag(ws, 3, protowire.BytesType)
	ws = protowire.AppendBytes(ws, repo)
	summary = protowire.AppendTag(summary, 9, protowire.BytesType)
	summary = protowire.AppendBytes(summary, ws)
	summary = protowire.AppendTag(summary, 17, protowire.BytesType)
	summary = protowire.AppendBytes(summary, meta)
	entry = protowire.AppendTag(entry, 1, protowire.BytesType)
	entry = protowire.AppendString(entry, id)
	entry = protowire.AppendTag(entry, 2, protowire.BytesType)
	entry = protowire.AppendBytes(entry, summary)
	all = protowire.AppendTag(all, 1, protowire.BytesType)
	all = protowire.AppendBytes(all, entry)
	if err := os.WriteFile(filepath.Join(appData, "jetbox_summaries_proto.pb"), all, 0o644); err != nil {
		t.Fatal(err)
	}
	grokSession(t, home, fx.repoA, "https://github.com/acme/repo-a.git", "01a20a89-0000-7000-8000-00000000000a", grokSecretA, old)
	grokSession(t, home, fx.repoB, "https://github.com/beta/repo-b.git", "01a20a89-0000-7000-8000-00000000000b", grokSecretB, old)
	copilotSession(t, home, fx.repoA, "acme/repo-a", "c0c0c0c0-0000-4000-8000-00000000000a", copilotSecretA, old)
	copilotSession(t, home, fx.repoB, "beta/repo-b", "c0c0c0c0-0000-4000-8000-00000000000b", copilotSecretB, old)
	opencodeSessions(t, filepath.Join(home, ".local", "share", "opencode"), fx.repoA, fx.repoB, old)
	museSession(t, home, fx.repoA, "01a20a89-0000-7000-8000-0000000000ca", museSecretA, old)
	museSession(t, home, fx.repoB, "01a20a89-0000-7000-8000-0000000000cb", museSecretB, old)
}

func museSession(t *testing.T, home, cwd, id, secret string, old time.Time) {
	t.Helper()
	at := strconv.FormatInt(old.UnixMicro(), 10)
	line := func(seq int, ptype, payload string) string {
		return `{"schema_version":1,"id":"` + id[:24] + strconv.Itoa(100000000000+seq) + `","stream":{"kind":"session","id":"` + id + `"},"sequence":` + strconv.Itoa(seq) +
			`,"recorded_at":` + at + `,"payload_type":"` + ptype + `","payload_schema_version":1,"payload":` + payload + `}`
	}
	day := old.Local()
	path := filepath.Join(home, ".local", "share", "muse", "sessions", day.Format("2006"), day.Format("01"), day.Format("02"), id, "session.jsonl")
	writeAged(t, path, old,
		line(1, "runtime.session.metadata", `{"kind":"metadata","record":{"build":{"semver":"1.4.25"},"model_id":"muse-spark-1.3","provider_id":"meta","workspace_root":`+jsonQuote(cwd)+`}}`),
		line(2, "runtime.session", `{"kind":"run","run_id":"r1","event":{"kind":"started","prompt":"`+secret+`"}}`),
		line(3, "runtime.session", `{"kind":"run","run_id":"r1","event":{"kind":"model_completed","model":"muse-spark-1.3","duration_ms":5,"usage":{"input_tokens":3,"cached_tokens":0,"output_tokens":1,"reasoning_tokens":0}}}`))
}

func copilotSession(t *testing.T, home, cwd, repo, id, secret string, old time.Time) {
	t.Helper()
	dir := filepath.Join(home, ".copilot", "session-state", id)
	at := old.Add(time.Second).Format(time.RFC3339Nano)
	line := func(typ, data string) string {
		return `{"type":"` + typ + `","id":"` + typ + `","timestamp":"` + at + `","data":` + data + `}`
	}
	writeAged(t, filepath.Join(dir, "workspace.yaml"), old, "id: "+id, "cwd: "+jsonQuote(cwd))
	writeAged(t, filepath.Join(dir, "events.jsonl"), old,
		line("session.start", `{"sessionId":"`+id+`","copilotVersion":"1.0.118","context":{"cwd":`+jsonQuote(cwd)+`}}`),
		line("session.context_changed", `{"cwd":`+jsonQuote(cwd)+`,"gitRoot":`+jsonQuote(cwd)+`,"repository":"`+repo+`","hostType":"github","repositoryHost":"github.com","branch":"main"}`),
		line("user.message", `{"content":"`+secret+`","messageId":"m1","interactionId":"i1"}`),
		line("assistant.turn_start", `{"interactionId":"i1"}`),
		line("session.usage_record", `{"apiCallIdFromUsageId":true,"usage":{"accounting":{"sourceSessionId":"`+id+`","sequence":1,"usageId":"c1"},"model":"claude-sonnet-4","initiator":"user","inputTokens":3,"outputTokens":1}}`),
		line("assistant.message", `{"messageId":"r1","originatingMessageId":"m1","model":"claude-sonnet-4","content":"ok","interactionId":"i1","apiCallId":"c1"}`))
}

func grokSession(t *testing.T, home, cwd, remote, id, secret string, old time.Time) {
	t.Helper()
	dir := filepath.Join(home, ".grok", "sessions", strings.ReplaceAll(url.QueryEscape(cwd), "+", "%20"), id)
	at := old.Add(time.Second)
	line := func(seq int, update string) string {
		return `{"timestamp":` + strconv.FormatInt(at.Unix(), 10) + `,"timestamp_us":` + strconv.FormatInt(at.UnixMicro()+int64(seq), 10) +
			`,"method":"session/update","params":{"sessionId":"` + id + `","update":` + update + `,"_meta":{"eventId":"` + id + `-` + strconv.Itoa(seq) + `"}}}`
	}
	writeAged(t, filepath.Join(dir, "summary.json"), old, `{"info":{"id":"`+id+`","cwd":`+jsonQuote(cwd)+`},"git_root_dir":`+jsonQuote(cwd)+`,"git_remotes":["`+remote+`"],"session_kind":"headless"}`)
	writeAged(t, filepath.Join(dir, "updates.jsonl"), old,
		line(1, `{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"`+secret+`"},"_meta":{"modelId":"grok-4.7","promptIndex":0}}`),
		line(2, `{"sessionUpdate":"turn_completed","prompt_id":"f2840af0-0251-4173-83ad-3d500b99e591","stop_reason":"end_turn","usage":{"inputTokens":3,"outputTokens":1,"totalTokens":4,"modelCalls":1,"modelUsage":{"grok-4.7-build":{"inputTokens":3,"outputTokens":1,"totalTokens":4,"modelCalls":1,"costUsdTicks":10000}}}}`))
}

func writeAged(t *testing.T, path string, at time.Time, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(path, at, at)
}

func (f *historyFixture) sentText() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for _, body := range f.traceBodies {
		b.Write(body)
	}
	for _, batches := range f.received {
		for _, logs := range batches {
			wire, _ := proto.Marshal(logs)
			b.Write(wire)
		}
	}
	return b.String()
}

func TestHistoryUploadSendsNothingAnUnselectedAgentWouldNotSendLive(t *testing.T) {
	everyone := []string{"antigravity", "claude", "codex", "copilot", "grok", "omp", "opencode", "muse"}
	all := []string{agySecret, codexSecret, ompSecret, ompNativeSecret, claudeNative, codexNative, grokSecretA, grokSecretB, copilotSecretA, copilotSecretB, museSecretA, museSecretB}
	all = append(all, opencodeSecrets()...)
	for _, tc := range []struct {
		name     string
		selected []string
		other    []string
		global   bool
		sent     int
		want     []string
	}{
		{"nothing selected", []string{}, nil, false, 0, nil},
		{"selected at setup", everyone, nil, false, 10 + len(opencodeSecrets()), all},
		{"selected only in the active profile, not the one uploading", []string{}, everyone, false, 0, nil},
		{"nothing selected, global project", []string{}, nil, true, 4 + len(opencodeSecrets())/2, append([]string{codexSecret, codexNative, grokSecretB, copilotSecretB, museSecretB}, opencodeSecrets()[min(1, len(opencodeSecrets())):]...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newHistoryFixture(t)
			agentContentSessions(t, fx)
			if err := config.UpdateProfile(fx.cfgDir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = tc.selected }); err != nil {
				t.Fatal(err)
			}
			if tc.other != nil {
				if err := config.UpdateProfile(fx.cfgDir, "other", func(p *config.Profile) { p.Harnesses = tc.other }); err != nil {
					t.Fatal(err)
				}
				file, err := config.LoadFile(fx.cfgDir)
				if err != nil {
					t.Fatal(err)
				}
				file.ActiveProfile = "other"
				if err := config.SaveFile(fx.cfgDir, file); err != nil {
					t.Fatal(err)
				}
			}
			if tc.global {
				if _, err := routing.Update(fx.stateDir, config.DefaultProfile, routing.Expect{Account: fx.account}, func(s *routing.State) error {
					s.Projects[1].Personal, s.Projects[1].Policy.Mode = true, config.ModeGlobal
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			out, _, err := termaRun{}.exec(t, "history", "upload", "--profile", config.DefaultProfile, "-o", "json")
			if err != nil {
				t.Fatalf("upload failed: %v\n%s", err, out)
			}
			if !strings.Contains(out, `"sent_sessions": `+strconv.Itoa(tc.sent)+`,`) {
				t.Fatalf("want %d sessions sent, summary:\n%s", tc.sent, out)
			}
			if tc.sent < 10+len(opencodeSecrets()) && !strings.Contains(out, `"not_selected"`) {
				t.Errorf("no not_selected skip in:\n%s", out)
			}
			sent := fx.sentText()
			for _, secret := range all {
				if got, want := strings.Contains(sent, secret), slices.Contains(tc.want, secret); got != want {
					t.Errorf("%q sent = %v, want %v", secret, got, want)
				}
			}
		})
	}
}

func TestHistoryReadsOnlyAgentsSupportedHere(t *testing.T) {
	names := func(goos string) []string {
		var out []string
		for _, s := range historySources(builtin.AgentsOn(t.TempDir(), goos), nil) {
			out = append(out, s.SourceSystem())
		}
		return out
	}
	for _, agent := range []string{"antigravity", "grok", "opencode", "muse"} {
		if slices.Contains(names("windows"), agent) {
			t.Errorf("windows reads %v", names("windows"))
		}
		if !slices.Contains(names("linux"), agent) {
			t.Errorf("linux reads %v", names("linux"))
		}
	}
}

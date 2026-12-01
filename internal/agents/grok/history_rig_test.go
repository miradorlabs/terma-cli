package grok

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

type grokRig struct {
	t         *testing.T
	home      string
	sessions  string
	collected string
	excluded  string
	none      string
	pol       config.Policy
	at        time.Time
}

func newGrokRig(t *testing.T) *grokRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("grok history is not read on Windows")
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("GROK_HOME", filepath.Join(home, ".grok"))
	none, _ := filepath.EvalSymlinks(t.TempDir())
	g := &grokRig{t: t, home: home, sessions: filepath.Join(home, ".grok", "sessions"), collected: hookruntest.InitRepo(t), excluded: hookruntest.InitRepo(t),
		none: none, at: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)}
	g.pol = hookruntest.Admitting(g.collected)
	for _, dir := range []string{g.collected, g.excluded, g.none} {
		hookruntest.WriteFile(g.t, dir, "file.txt", "made-up file\n")
	}
	return g
}

func (g *grokRig) remote(dir string) string {
	return "https://github.com/acme/" + filepath.Base(dir) + ".git"
}

func groupName(cwd string) string { return strings.ReplaceAll(url.QueryEscape(cwd), "+", "%20") }

func (g *grokRig) session(cwd, id string, summary map[string]any, lines ...string) string {
	g.t.Helper()
	dir := filepath.Join(g.sessions, groupName(cwd), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		g.t.Fatal(err)
	}
	s := map[string]any{
		"info": map[string]any{"id": id, "cwd": cwd}, "created_at": g.at.Format(time.RFC3339Nano), "updated_at": g.at.Add(time.Hour).Format(time.RFC3339Nano),
		"current_model_id": "grok-4.7", "session_kind": "headless", "generated_title": "TITLE-" + id, "sandbox_profile": "off",
	}
	if cwd == g.collected || strings.HasPrefix(cwd, g.collected+"/") {
		s["git_root_dir"], s["git_remotes"], s["head_branch"] = g.collected, []string{g.remote(g.collected)}, "main"
	}
	maps.Copy(s, summary)
	g.write(filepath.Join(dir, grokSummaryName), mustJSON(g.t, s))
	if lines != nil {
		g.write(filepath.Join(dir, grokUpdatesName), strings.Join(lines, "\n")+"\n")
	}
	return dir
}

func (g *grokRig) write(path, body string) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		g.t.Fatal(err)
	}
	old := g.at.Add(2 * time.Hour)
	_ = os.Chtimes(path, old, old)
}

func (g *grokRig) meta(parentDir, parentID, childID string, extra map[string]any) {
	m := map[string]any{"subagent_id": childID, "parent_session_id": parentID, "child_session_id": childID, "subagent_type": "general-purpose",
		"status": "completed", "started_at": g.at.Add(5 * time.Second).Format(time.RFC3339Nano)}
	maps.Copy(m, extra)
	g.write(filepath.Join(parentDir, grokSubagents, childID, grokMetaName), mustJSON(g.t, m))
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type grokLines struct {
	t   *testing.T
	id  string
	seq int
	at  time.Time
	out []string
}

func (g *grokRig) lines(id string) *grokLines { return &grokLines{t: g.t, id: id, at: g.at} }

func (l *grokLines) raw(update map[string]any, meta map[string]any) *grokLines {
	l.seq++
	l.at = l.at.Add(time.Second)
	m := map[string]any{"eventId": l.id + "-" + strconv.Itoa(l.seq), "agentTimestampMs": l.at.UnixMilli()}
	maps.Copy(m, meta)
	for k, v := range m {
		if v == nil {
			delete(m, k)
		}
	}
	line := map[string]any{"timestamp": l.at.Unix(), "timestamp_us": l.at.UnixMicro(), "method": "session/update",
		"params": map[string]any{"sessionId": l.id, "update": update, "_meta": m}}
	l.out = append(l.out, mustJSON(l.t, line))
	return l
}

func (l *grokLines) add(update map[string]any) *grokLines { return l.raw(update, nil) }

func (l *grokLines) user(text string, index int) *grokLines {
	return l.add(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"type": "text", "text": text},
		"_meta": map[string]any{"modelId": "grok-4.7", "promptIndex": index}})
}

func (l *grokLines) synthetic(text string) *grokLines {
	return l.add(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"type": "text", "text": text},
		"_meta": map[string]any{"modelId": "grok-4.7", "promptIndex": 0, "syntheticPrompt": true}})
}

func (l *grokLines) reply(text string) *grokLines {
	return l.add(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}})
}

func (l *grokLines) tool(id, name string, input map[string]any, output any, notRun string) *grokLines {
	l.add(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "rawInput": input, "_meta": map[string]any{"x.ai/tool": map[string]any{"name": name}}})
	full := maps.Clone(input)
	full["variant"] = "V"
	l.add(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "status": nil, "rawInput": full,
		"_meta": map[string]any{"x.ai/tool": map[string]any{"name": name}}})
	status := "completed"
	end := map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "rawOutput": output}
	if notRun != "" {
		status = "failed"
		end["_meta"] = map[string]any{"toolNotRun": notRun}
	}
	end["status"] = status
	return l.add(end)
}

func usage(model string, in, out int64, ticks any) map[string]any {
	mu := map[string]any{"inputTokens": in, "outputTokens": out, "totalTokens": in + out, "cachedReadTokens": in / 2, "cacheCreationTokens": 0,
		"reasoningTokens": out / 2, "modelCalls": 1, "apiDurationMs": 1200}
	if ticks != nil {
		mu["costUsdTicks"] = ticks
	}
	top := maps.Clone(mu)
	top["modelUsage"] = map[string]any{model: mu}
	if ticks == nil {
		top["usageIsIncomplete"] = true
	}
	return top
}

func (l *grokLines) done(promptID string, u map[string]any) *grokLines {
	return l.add(map[string]any{"sessionUpdate": "turn_completed", "prompt_id": promptID, "stop_reason": "end_turn", "elapsed_ms": 2000, "usage": u})
}

type grokSeen struct {
	name   string
	native bool
	at     uint64
	attrs  map[string]*commonpb.AnyValue
}

func (r grokSeen) str(k string) string { return r.attrs[k].GetStringValue() }

func (r grokSeen) num(k string) int64 { return r.attrs[k].GetIntValue() }

func (r grokSeen) has(k string) bool { _, ok := r.attrs[k]; return ok }

func (g *grokRig) discover() map[string]agents.HistoryFile {
	g.t.Helper()
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Now: g.at.Add(48 * time.Hour), ActiveWindow: time.Minute})
	if err != nil {
		g.t.Fatal(err)
	}
	out := map[string]agents.HistoryFile{}
	for _, f := range files {
		out[f.SessionID] = f
	}
	return out
}

func policyRoutes(pol config.Policy) func(cwd, fallbackRepoURL, origin string, outsideGit bool) bool {
	return func(_, _, origin string, outsideGit bool) bool {
		if outsideGit {
			return pol.Global()
		}
		return pol.Admits(config.Repository{Origin: origin})
	}
}

func (g *grokRig) upload(id string) ([]grokSeen, error) {
	return g.readWith(id, agents.HistoryReadOptions{IncludeSupplemental: true, RoutesWith: policyRoutes(g.pol), ParentPresent: func(string) bool { return true }})
}

func (g *grokRig) mustUpload(id string) []grokSeen {
	g.t.Helper()
	recs, err := g.upload(id)
	if err != nil {
		g.t.Fatalf("upload %s: %v", id, err)
	}
	return recs
}

func (g *grokRig) count(id string) (int, error) {
	n := 0
	f, ok := g.discover()[id]
	if !ok {
		g.t.Fatalf("session %s not discovered", id)
	}
	err := Agent{}.ReadHistory(context.Background(), f, agents.HistoryReadOptions{}, func(s agents.HistorySegment) error {
		n += s.RecordCount
		return nil
	})
	return n, err
}

func (g *grokRig) readWith(id string, opts agents.HistoryReadOptions) ([]grokSeen, error) {
	g.t.Helper()
	f, ok := g.discover()[id]
	if !ok {
		g.t.Fatalf("session %s not discovered", id)
	}
	var out []grokSeen
	err := Agent{}.ReadHistory(context.Background(), f, opts, func(s agents.HistorySegment) error {
		n := 0
		for i, ld := range []*logspb.LogsData{s.NativeLogs, s.SupplementalLogs} {
			for _, rl := range ld.GetResourceLogs() {
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						r := grokSeen{name: lr.GetEventName(), native: i == 0, at: lr.GetTimeUnixNano(), attrs: map[string]*commonpb.AnyValue{}}
						for _, kv := range append(slicesClone(rl.GetResource().GetAttributes()), lr.GetAttributes()...) {
							r.attrs[kv.GetKey()] = kv.GetValue()
						}
						out = append(out, r)
						n++
					}
				}
			}
		}
		if n != s.RecordCount {
			g.t.Errorf("segment says %d records, carries %d", s.RecordCount, n)
		}
		return nil
	})
	return out, err
}

func slicesClone(kvs []*commonpb.KeyValue) []*commonpb.KeyValue {
	return append([]*commonpb.KeyValue(nil), kvs...)
}

func named(recs []grokSeen, name string) []grokSeen {
	var out []grokSeen
	for _, r := range recs {
		if r.name == name {
			out = append(out, r)
		}
	}
	return out
}

func sentText(recs []grokSeen) string {
	var b strings.Builder
	for _, r := range recs {
		for k, v := range r.attrs {
			b.WriteString(k + "=" + v.String() + "\n")
		}
	}
	return b.String()
}

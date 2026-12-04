package antigravity

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type historyRig struct {
	t       *testing.T
	home    string
	appData string
	entries map[string][]byte
}

func newHistoryRig(t *testing.T) *historyRig {
	t.Helper()
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("T3CODE_HOME", filepath.Join(home, "t3"))
	g := &historyRig{t: t, home: home, appData: filepath.Join(home, ".gemini", "antigravity-cli"), entries: map[string][]byte{}}
	if err := os.MkdirAll(filepath.Join(g.appData, "brain"), 0o755); err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *historyRig) t3AppData(instance, id string) string {
	g.t.Helper()
	dir := filepath.Join(g.home, "t3", "userdata", "providers", instance, id, t3AppDataDir)
	if err := os.MkdirAll(filepath.Join(dir, "brain"), 0o755); err != nil {
		g.t.Fatal(err)
	}
	return dir
}

func (g *historyRig) conversationIn(appData, id string, lines ...string) string {
	g.t.Helper()
	path := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		g.t.Fatal(err)
	}
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		g.t.Fatal(err)
	}
	return path
}

func (g *historyRig) conversation(id string, lines ...string) string {
	return g.conversationIn(g.appData, id, lines...)
}

func (g *historyRig) fixture(id, name string) string {
	g.t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		g.t.Fatal(err)
	}
	return g.conversation(id, strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")...)
}

func fileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String()
}

func encodeWorkspace(w antigravityWorkspace) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, fileURI(w.folder))
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	b = protowire.AppendString(b, fileURI(filepath.Join(w.folder, "ignored-git-root")))
	if w.repoURL != "" {
		var repo []byte
		repo = protowire.AppendTag(repo, 1, protowire.BytesType)
		repo = protowire.AppendString(repo, "made-up/name")
		repo = protowire.AppendTag(repo, 2, protowire.BytesType)
		repo = protowire.AppendString(repo, w.repoURL)
		b = protowire.AppendTag(b, 3, protowire.BytesType)
		b = protowire.AppendBytes(b, repo)
	}
	if w.branch != "" {
		b = protowire.AppendTag(b, 4, protowire.BytesType)
		b = protowire.AppendString(b, w.branch)
	}
	return b
}

func encodeSummary(s antigravitySummary) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, "made-up preview")
	b = protowire.AppendTag(b, 5, protowire.VarintType)
	b = protowire.AppendVarint(b, 1)
	for _, w := range s.workspaces {
		b = protowire.AppendTag(b, 9, protowire.BytesType)
		b = protowire.AppendBytes(b, encodeWorkspace(w))
	}
	var meta []byte
	if s.parentID != "" {
		meta = protowire.AppendTag(meta, 5, protowire.BytesType)
		meta = protowire.AppendString(meta, s.parentID)
	}
	if s.agentName != "" {
		var agent []byte
		agent = protowire.AppendTag(agent, 1, protowire.BytesType)
		agent = protowire.AppendString(agent, s.agentName)
		meta = protowire.AppendTag(meta, 8, protowire.BytesType)
		meta = protowire.AppendBytes(meta, agent)
	}
	b = protowire.AppendTag(b, 17, protowire.BytesType)
	return protowire.AppendBytes(b, meta)
}

func (g *historyRig) summary(id string, s antigravitySummary) {
	g.summaryIn(g.appData, id, s)
}

func (g *historyRig) summaryIn(appData, id string, s antigravitySummary) {
	g.t.Helper()
	var entry []byte
	entry = protowire.AppendTag(entry, 1, protowire.BytesType)
	entry = protowire.AppendString(entry, id)
	entry = protowire.AppendTag(entry, 2, protowire.BytesType)
	entry = protowire.AppendBytes(entry, encodeSummary(s))
	g.entries[appData+"\x00"+id] = entry
	var all []byte
	for key, e := range g.entries {
		if strings.HasPrefix(key, appData+"\x00") {
			all = protowire.AppendTag(all, 1, protowire.BytesType)
			all = protowire.AppendBytes(all, e)
		}
	}
	if err := os.WriteFile(filepath.Join(appData, antigravitySummariesName), all, 0o644); err != nil {
		g.t.Fatal(err)
	}
}

func repoWorkspace(root string) antigravityWorkspace {
	return antigravityWorkspace{folder: root, repoURL: "https://github.com/acme/" + filepath.Base(root) + ".git", branch: "main"}
}

func (g *historyRig) discover() map[string]agents.HistoryFile {
	g.t.Helper()
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if err != nil {
		g.t.Fatal(err)
	}
	out := map[string]agents.HistoryFile{}
	for _, f := range files {
		out[f.SessionID] = f
	}
	return out
}

func (g *historyRig) readSegments(id string, opts agents.HistoryReadOptions) []agents.HistorySegment {
	g.t.Helper()
	f, ok := g.discover()[id]
	if !ok {
		g.t.Fatalf("session %s not discovered", id)
	}
	var segs []agents.HistorySegment
	if err := (Agent{}).ReadHistory(context.Background(), f, opts, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		return nil
	}); err != nil {
		g.t.Fatal(err)
	}
	return segs
}

type historyRecord struct {
	name  string
	nanos uint64
	attrs []*commonpb.KeyValue
}

func (r historyRecord) attr(key string) (*commonpb.AnyValue, bool) {
	for _, kv := range r.attrs {
		if kv.GetKey() == key {
			return kv.GetValue(), true
		}
	}
	return nil, false
}

func (r historyRecord) str(key string) string {
	v, _ := r.attr(key)
	return v.GetStringValue()
}

func (g *historyRig) read(id string, opts agents.HistoryReadOptions) ([]historyRecord, int) {
	g.t.Helper()
	f, ok := g.discover()[id]
	if !ok {
		g.t.Fatalf("session %s not discovered", id)
	}
	var out []historyRecord
	count := 0
	err := Agent{}.ReadHistory(context.Background(), f, opts, func(seg agents.HistorySegment) error {
		count += seg.RecordCount
		for _, rl := range seg.SupplementalLogs.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					out = append(out, recordOf(lr))
				}
			}
		}
		return nil
	})
	if err != nil {
		g.t.Fatal(err)
	}
	return out, count
}

func recordOf(lr *logspb.LogRecord) historyRecord {
	return historyRecord{name: lr.GetEventName(), nanos: lr.GetTimeUnixNano(), attrs: lr.GetAttributes()}
}

func named(records []historyRecord, name string) []historyRecord {
	var out []historyRecord
	for _, r := range records {
		if r.name == name {
			out = append(out, r)
		}
	}
	return out
}

func byToolCallID(records []historyRecord, name string) map[string]historyRecord {
	out := map[string]historyRecord{}
	for _, r := range named(records, name) {
		out[r.str("gen_ai.tool.call.id")] = r
	}
	return out
}

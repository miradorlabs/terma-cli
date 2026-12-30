package opencode

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const ddlV1 = `
CREATE TABLE project (id text PRIMARY KEY, worktree text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, sandboxes text NOT NULL);
CREATE TABLE session (id text PRIMARY KEY, project_id text NOT NULL, workspace_id text, parent_id text, slug text NOT NULL, directory text NOT NULL, path text, title text NOT NULL, version text NOT NULL, share_url text, cost real DEFAULT 0 NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, time_compacting integer, time_archived integer);
CREATE TABLE message (id text PRIMARY KEY, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);
CREATE TABLE part (id text PRIMARY KEY, message_id text NOT NULL, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);
CREATE INDEX message_session_idx ON message (session_id);
CREATE INDEX part_session_idx ON part (session_id);
CREATE TABLE account (id text PRIMARY KEY, secret text);
INSERT INTO account VALUES ('acct', 'NEVER-READ-THIS');`

const ddlV2a = `
CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL, workspace_id text, parent_id text, fork_session_id text, fork_boundary text, slug text NOT NULL, directory text NOT NULL, path text, title text, version text NOT NULL, cost real DEFAULT 0 NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, time_idle integer, time_compacting integer, time_archived integer);
CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);
CREATE INDEX session_message_session_seq_idx ON session_message (session_id, seq);`

const ddlV2bExtra = `
ALTER TABLE session_v2 ADD time_busy integer;
CREATE TABLE session_part (message_id text NOT NULL, session_id text NOT NULL, ordinal integer NOT NULL, type text NOT NULL, call_id text, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL, PRIMARY KEY (message_id, ordinal));
CREATE INDEX session_part_session_message_idx ON session_part (session_id, message_id, ordinal);`

const t0 = int64(1795000000000)

type ocFixture struct {
	t    *testing.T
	path string
	db   *sql.DB
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks need Developer Mode or an elevated account on Windows: %v", err)
		}
		t.Fatal(err)
	}
}

func writableDSN(path string) string {
	return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String()
}

func newFixture(t *testing.T, path string, ddl ...string) *ocFixture {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", writableDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	f := &ocFixture{t: t, path: path, db: db}
	for _, d := range ddl {
		f.exec(d)
	}
	t.Cleanup(func() { _ = db.Close() })
	return f
}

func (f *ocFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *ocFixture) close() {
	f.t.Helper()
	if err := f.db.Close(); err != nil {
		f.t.Fatal(err)
	}
}

func js(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

type obj = map[string]any

func (f *ocFixture) v1Session(id, parent, dir, title string, created int64) {
	var p any
	if parent != "" {
		p = parent
	}
	f.exec(`INSERT INTO session (id, project_id, parent_id, slug, directory, title, version, time_created, time_updated) VALUES (?, 'p', ?, 's', ?, ?, '1.19.6', ?, ?)`, id, p, dir, title, created, created+1000)
}

func (f *ocFixture) v1Msg(sid, id string, created int64, data obj) {
	f.exec(`INSERT INTO message VALUES (?, ?, ?, ?, ?)`, id, sid, created, created+1, js(data))
}

func (f *ocFixture) v1Part(sid, msgID, id string, created int64, data obj) {
	f.exec(`INSERT INTO part VALUES (?, ?, ?, ?, ?, ?)`, id, msgID, sid, created, created+1, js(data))
}

func (f *ocFixture) v2Session(id, parent, dir, title string, created int64, extra obj) {
	var p any
	if parent != "" {
		p = parent
	}
	f.exec(`INSERT INTO session_v2 (id, project_id, parent_id, slug, directory, title, version, time_created, time_updated) VALUES (?, 'p', ?, 's', ?, ?, '2.4.4', ?, ?)`, id, p, dir, title, created, created+1000)
	for k, v := range extra {
		f.exec(`UPDATE session_v2 SET `+k+` = ? WHERE id = ?`, v, id)
	}
}

func (f *ocFixture) v2Msg(sid, id, kind string, seq, created int64, data obj) {
	f.exec(`INSERT INTO session_message VALUES (?, ?, ?, ?, ?, ?, ?)`, id, sid, kind, seq, created, created+1, js(data))
}

func (f *ocFixture) v2Part(sid, msgID string, ordinal int, kind, callID string, created int64, data obj) {
	f.exec(`INSERT INTO session_part VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, msgID, sid, ordinal, kind, callID, created, created+1, js(data))
}

func userMsg(created int64) obj {
	return obj{"role": "user", "time": obj{"created": created}, "agent": "build", "model": obj{"providerID": "fake", "modelID": "m"}}
}

func asstMsg(parent, cwd string, created int64, extra obj) obj {
	m := obj{
		"role": "assistant", "parentID": parent, "modelID": "m", "providerID": "fake", "mode": "build",
		"path": obj{"cwd": cwd, "root": cwd}, "cost": 0.5, "finish": "stop",
		"tokens": obj{"input": 10, "output": 2, "reasoning": 1, "cache": obj{"read": 3, "write": 4}},
		"time":   obj{"created": created, "completed": created + 50},
	}
	maps.Copy(m, extra)
	return m
}

type collected struct {
	segs    []agents.HistorySegment
	spans   []*tracepb.Span
	logs    []*logspb.LogRecord
	touched []*logspb.LogRecord
	supp    []*logspb.LogRecord
}

func readAll(t *testing.T, file agents.HistoryFile, opts agents.HistoryReadOptions) (collected, error) {
	t.Helper()
	var c collected
	err := Agent{}.ReadHistory(context.Background(), file, opts, func(seg agents.HistorySegment) error {
		c.segs = append(c.segs, seg)
		for _, m := range []proto.Message{seg.NativeTraces, seg.NativeLogs, seg.SupplementalLogs} {
			if m == nil || !m.ProtoReflect().IsValid() {
				continue
			}
			if _, err := proto.Marshal(m); err != nil {
				t.Fatalf("marshal: %v", err)
			}
		}
		for _, rs := range seg.NativeTraces.GetResourceSpans() {
			for _, ss := range rs.ScopeSpans {
				c.spans = append(c.spans, ss.Spans...)
			}
		}
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				c.logs = append(c.logs, sl.LogRecords...)
			}
		}
		for _, rl := range seg.SupplementalLogs.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					c.supp = append(c.supp, lr)
					if lr.EventName == "terma.files.touched" {
						c.touched = append(c.touched, lr)
					}
				}
			}
		}
		return nil
	})
	return c, err
}

func mustRead(t *testing.T, path, id string, parentPresent func(string) bool) collected {
	t.Helper()
	c, err := readAll(t, agents.HistoryFile{SourceSystem: name, SessionID: id, Path: path}, agents.HistoryReadOptions{IncludeSupplemental: true, ParentPresent: parentPresent})
	if err != nil {
		t.Fatal(err)
	}
	pass1, err := readAll(t, agents.HistoryFile{SourceSystem: name, SessionID: id, Path: path}, agents.HistoryReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(pass1.segs) != len(c.segs) {
		t.Fatalf("pass 1 has %d segments, pass 2 %d", len(pass1.segs), len(c.segs))
	}
	for i := range c.segs {
		if pass1.segs[i].Cwd != c.segs[i].Cwd || pass1.segs[i].RecordCount != c.segs[i].RecordCount {
			t.Fatalf("segment %d: pass 1 %q/%d, pass 2 %q/%d", i, pass1.segs[i].Cwd, pass1.segs[i].RecordCount, c.segs[i].Cwd, c.segs[i].RecordCount)
		}
		if n := countRecords(c.segs[i]); n != c.segs[i].RecordCount {
			t.Fatalf("segment %d counts %d records but holds %d", i, c.segs[i].RecordCount, n)
		}
	}
	return c
}

func countRecords(seg agents.HistorySegment) int {
	n := 0
	for _, rs := range seg.NativeTraces.GetResourceSpans() {
		for _, ss := range rs.ScopeSpans {
			n += len(ss.Spans)
		}
	}
	for _, ld := range []*logspb.LogsData{seg.NativeLogs, seg.SupplementalLogs} {
		for _, rl := range ld.GetResourceLogs() {
			for _, sl := range rl.ScopeLogs {
				n += len(sl.LogRecords)
			}
		}
	}
	return n
}

func attr(kv []*commonpb.KeyValue, key string) (*commonpb.AnyValue, bool) {
	for _, a := range kv {
		if a.Key == key {
			return a.Value, true
		}
	}
	return nil, false
}

func attrStr(kv []*commonpb.KeyValue, key string) string {
	v, _ := attr(kv, key)
	return v.GetStringValue()
}

func attrStrs(kv []*commonpb.KeyValue, key string) []string {
	v, _ := attr(kv, key)
	var out []string
	for _, s := range v.GetArrayValue().GetValues() {
		out = append(out, s.GetStringValue())
	}
	return out
}

func (c collected) span(name string) *tracepb.Span {
	for _, s := range c.spans {
		if s.Name == name {
			return s
		}
	}
	return nil
}

func (c collected) toolSpan(callID string) *tracepb.Span {
	for _, s := range c.spans {
		if attrStr(s.Attributes, "gen_ai.tool.call.id") == callID {
			return s
		}
	}
	return nil
}

func (c collected) events(event string) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, l := range c.logs {
		if attrStr(l.Attributes, "event.name") == event {
			out = append(out, l)
		}
	}
	return out
}

func (c collected) cwds() []string {
	var out []string
	for _, s := range c.segs {
		if !slices.Contains(out, s.Cwd) {
			out = append(out, s.Cwd)
		}
	}
	return out
}

func discover(t *testing.T, now time.Time, window time.Duration) []agents.HistoryFile {
	t.Helper()
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Now: now, ActiveWindow: window})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("OPENCODE_DB", "")
	return filepath.Join(home, ".local", "share", "opencode")
}

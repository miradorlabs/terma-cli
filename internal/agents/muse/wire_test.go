package muse

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	fixtureRoot  = "01a23d83-f8cd-7f70-952f-029d765f315f"
	fixtureChild = "ce6a667b-e307-7e8b-836c-96c48230dca3"
	fixtureWS    = "/work/widgets"
	fixtureURL   = "https://github.com/acme/widgets"
)

func fixturePath() string {
	return filepath.Join("testdata", "sessions", fixtureRoot, sessionFile)
}

func wireFixture(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "termacli_logs_muse_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var logs logspb.LogsData
	if err := protojson.Unmarshal(data, &logs); err != nil {
		t.Fatal(err)
	}
	return recordKeys(&logs, func(kv *commonpb.KeyValue) bool { return kv.Key == semconv.VCSRepositoryURLFullKey })
}

func recordKeys(logs *logspb.LogsData, drop func(*commonpb.KeyValue) bool) []string {
	var out []string
	for _, rl := range logs.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			for _, lr := range sl.GetLogRecords() {
				attrs := map[string]any{}
				for _, kv := range lr.GetAttributes() {
					if drop == nil || !drop(kv) {
						attrs[kv.Key] = plain(kv.GetValue())
					}
				}
				b, _ := json.Marshal(map[string]any{"name": lr.GetEventName(), "time": lr.GetTimeUnixNano(), "attrs": attrs})
				out = append(out, string(b))
			}
		}
	}
	slices.Sort(out)
	return out
}

func plain(v *commonpb.AnyValue) any {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_BoolValue:
		return x.BoolValue
	case *commonpb.AnyValue_IntValue:
		return x.IntValue
	case *commonpb.AnyValue_DoubleValue:
		return x.DoubleValue
	case *commonpb.AnyValue_ArrayValue:
		var out []any
		for _, e := range x.ArrayValue.GetValues() {
			out = append(out, plain(e))
		}
		return out
	case *commonpb.AnyValue_KvlistValue:
		out := map[string]any{}
		for _, kv := range x.KvlistValue.GetValues() {
			out[kv.Key] = plain(kv.GetValue())
		}
		return out
	}
	return nil
}

func asDelivered(logs *logspb.LogsData) {
	for _, rl := range logs.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			for _, lr := range sl.GetLogRecords() {
				if lr.GetEventName() != semconv.TermaFilesTouchedEvent {
					continue
				}
				for _, kv := range lr.GetAttributes() {
					if kv.Key != semconv.TermaFilesPathsKey {
						continue
					}
					for _, e := range kv.GetValue().GetArrayValue().GetValues() {
						rel, _ := filepath.Rel(fixtureWS, e.GetStringValue())
						e.Value = &commonpb.AnyValue_StringValue{StringValue: rel}
					}
				}
				lr.Attributes = append(lr.Attributes, &commonpb.KeyValue{Key: semconv.TermaCheckoutIDKey, Value: anyValue(hookrun.CheckoutID(fixtureWS))})
			}
		}
	}
}

func admitAll(string, string, bool) bool { return true }

func historyLogs(t *testing.T, path string, opts agents.HistoryReadOptions) ([]agents.HistorySegment, *logspb.LogsData) {
	t.Helper()
	id := filepath.Base(filepath.Dir(path))
	var segs []agents.HistorySegment
	err := Agent{}.ReadHistory(context.Background(), agents.HistoryFile{SourceSystem: museTool, SessionID: id, Path: path}, opts, func(s agents.HistorySegment) error {
		segs = append(segs, s)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	all := &logspb.LogsData{}
	for _, s := range segs {
		if s.SupplementalLogs != nil {
			all.ResourceLogs = append(all.ResourceLogs, s.SupplementalLogs.ResourceLogs...)
		}
	}
	return segs, all
}

func TestSessionLogMatchesTheWireFixture(t *testing.T) {
	segs, logs := historyLogs(t, fixturePath(), agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: admitAll})
	asDelivered(logs)
	got, want := recordKeys(logs, nil), wireFixture(t)
	if len(want) != 53 {
		t.Fatalf("fixture has %d records, want 53", len(want))
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("missing record:\n%s", w)
		}
	}
	for _, g := range got {
		if !slices.Contains(want, g) {
			t.Errorf("unexpected record:\n%s", g)
		}
	}
	for _, s := range segs {
		if s.Cwd != fixtureWS || s.FallbackBranch != "main" || s.SessionID != fixtureRoot {
			t.Errorf("segment routing %q %q %q", s.Cwd, s.FallbackBranch, s.SessionID)
		}
	}
	for _, leaked := range []string{"SECRET_REASONING", "SECRET_OBJECTIVE", "SECRET_SUMMARY", "SECRET_TEXT", "SECRET_API_REASON", "SECRET_TOOL_REASON", "main/workflow-agent"} {
		if strings.Contains(strings.Join(got, "\n"), leaked) {
			t.Errorf("%s reached the wire", leaked)
		}
	}
}

func TestChildLinkComesBeforeTheChildsRecords(t *testing.T) {
	_, logs := historyLogs(t, fixturePath(), agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: admitAll})
	linked := false
	for _, rl := range logs.GetResourceLogs() {
		for _, lr := range rl.GetScopeLogs()[0].GetLogRecords() {
			sid := lr.GetAttributes()[0].GetValue().GetStringValue()
			if sid != fixtureChild {
				continue
			}
			if lr.GetEventName() == semconv.TermaSessionStartEvent {
				linked = true
			} else if !linked {
				t.Fatalf("%s for the child before its link", lr.GetEventName())
			}
		}
	}
	if !linked {
		t.Fatal("no child link")
	}
}

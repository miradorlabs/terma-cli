package relay

import (
	"bytes"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestFilterQueuedNoOpSkipsRemarshal(t *testing.T) {
	t.Parallel()
	r := newRelay(Options{Dir: t.TempDir(), Token: token})
	proj := &projectRoute{account: accountA, enrollment: "enr-1", tool: "claude-code"}

	marshal := func(m proto.Message) []byte {
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	cases := []struct {
		name string
		sig  Signal
		msg  proto.Message
		pol  Policy
	}{
		{
			name: "logs_matching_user_no_withholding",
			sig:  Logs,
			msg: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
				Resource:  &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "claude-code"), kv(semconv.TermaUserIDKey, "user-a")}},
				ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", "s1"), kv("event.name", "api_request")}}}}},
			}}},
			pol: Policy{User: "user-a", UserAccount: accountA},
		},
		{
			name: "logs_no_user_no_withholding",
			sig:  Logs,
			msg: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
				Resource:  &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "claude-code")}},
				ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", "s1")}}}}},
			}}},
			pol: Policy{},
		},
		{
			name: "traces_matching_user",
			sig:  Traces,
			msg: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
				Resource:   &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "codex"), kv(semconv.TermaUserIDKey, "user-a")}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{Name: "turn", Attributes: []*commonpb.KeyValue{kv("session.id", "s1")}}}}},
			}}},
			pol: Policy{User: "user-a", UserAccount: accountA},
		},
		{
			name: "metrics_matching_user",
			sig:  Metrics,
			msg: &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "codex"), kv(semconv.TermaUserIDKey, "user-a")}},
				ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
					Name: "tokens",
					Data: &metricspb.Metric_Gauge{Gauge: &metricspb.Gauge{DataPoints: []*metricspb.NumberDataPoint{{
						Attributes: []*commonpb.KeyValue{kv("model", "m1")},
						Value:      &metricspb.NumberDataPoint_AsInt{AsInt: 1},
					}}}},
				}}}},
			}}},
			pol: Policy{User: "user-a", UserAccount: accountA},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := marshal(tc.msg)
			out, tl := r.filterQueued(tc.sig, body, tc.pol, proj)
			if tl.withheld != 0 || len(tl.unclassified) != 0 {
				t.Fatalf("unexpected tally: %+v", tl)
			}
			if len(out) != len(body) || &out[0] != &body[0] {
				t.Fatalf("filterQueued re-marshaled an unchanged %s payload", tc.sig)
			}
		})
	}
}

func TestFilterQueuedMutatedPaths(t *testing.T) {
	t.Parallel()
	r := newRelay(Options{Dir: t.TempDir(), Token: token})
	proj := &projectRoute{account: accountA, enrollment: "enr-1", tool: "claude-code"}

	marshal := func(m proto.Message) []byte {
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	t.Run("stamps_missing_user", func(t *testing.T) {
		body := marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
			Resource:  &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "claude-code")}},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", "s1")}}}}},
		}}})
		out, _ := r.filterQueued(Logs, body, Policy{User: "user-a", UserAccount: accountA}, proj)
		if &out[0] == &body[0] {
			t.Fatal("expected re-marshal when stamping user")
		}
		var got logspb.LogsData
		if err := proto.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if v := attr(got.ResourceLogs[0].Resource.Attributes, semconv.TermaUserIDKey); v != "user-a" {
			t.Fatalf("user = %q, want user-a", v)
		}
	})

	t.Run("deduplicates_and_updates_user", func(t *testing.T) {
		body := marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				kv("service.name", "claude-code"),
				kv(semconv.TermaUserIDKey, "stale"),
				kv(semconv.TermaUserIDKey, "user-a"),
			}},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", "s1")}}}}},
		}}})
		out, _ := r.filterQueued(Logs, body, Policy{User: "user-a", UserAccount: accountA}, proj)
		var got logspb.LogsData
		if err := proto.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, a := range got.ResourceLogs[0].Resource.Attributes {
			if a.GetKey() == semconv.TermaUserIDKey {
				count++
				if a.GetValue().GetStringValue() != "user-a" {
					t.Fatalf("user = %q, want user-a", a.GetValue().GetStringValue())
				}
			}
		}
		if count != 1 {
			t.Fatalf("user attr count = %d, want 1", count)
		}
	})

	t.Run("strips_stale_user_on_account_mismatch", func(t *testing.T) {
		body := marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
			Resource:  &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "claude-code"), kv(semconv.TermaUserIDKey, "user-b")}},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", "s1")}}}}},
		}}})
		out, _ := r.filterQueued(Logs, body, Policy{User: "user-b", UserAccount: accountB}, proj)
		var got logspb.LogsData
		if err := proto.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if v := attr(got.ResourceLogs[0].Resource.Attributes, semconv.TermaUserIDKey); v != "" {
			t.Fatalf("stale user survived: %q", v)
		}
	})

	t.Run("withholds_prompt_and_remarshals", func(t *testing.T) {
		body := marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "claude-code"), kv(semconv.TermaUserIDKey, "user-a")}},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
				Attributes: []*commonpb.KeyValue{kv("session.id", "s1"), kv("event.name", "user_prompt"), kv("prompt", "SECRET_PROMPT")},
			}}}},
		}}})
		out, tl := r.filterQueued(Logs, body, Policy{User: "user-a", UserAccount: accountA, IncludePrompts: false, IncludeToolContent: true}, proj)
		if tl.withheld == 0 || &out[0] == &body[0] {
			t.Fatalf("expected prompt withholding and remarshal, tally=%+v", tl)
		}
		var got logspb.LogsData
		if err := proto.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if v := attr(got.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Attributes, "prompt"); v == "SECRET_PROMPT" {
			t.Fatalf("prompt was not withheld: %q", v)
		}
	})

	t.Run("duplicate_parts_key_with_tool_secret_remarshals", func(t *testing.T) {
		dupMsg := `[{"role":"user","parts":[{"type":"tool_call","arguments":"DUP_PARTS_SECRET"}],"parts":[{"type":"text","content":"hello"}]}]`
		body := marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "omp"), kv(semconv.TermaUserIDKey, "user-a")}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				Name:       "chat",
				Attributes: []*commonpb.KeyValue{kv("session.id", "s1"), kv("gen_ai.input.messages", dupMsg)},
			}}}},
		}}})
		out, _ := r.filterQueued(Traces, body, Policy{User: "user-a", UserAccount: accountA, IncludePrompts: true, IncludeToolContent: false}, proj)
		if bytes.Contains(out, []byte("DUP_PARTS_SECRET")) {
			t.Fatalf("duplicate parts tool secret leaked in forwarded bytes: %q", out)
		}
		if &out[0] == &body[0] {
			t.Fatal("expected re-marshal when duplicate parts were stripped")
		}
	})

	t.Run("pretty_printed_text_only_message_has_zero_withheld_tally", func(t *testing.T) {
		prettyMsg := `[ { "role": "user", "parts": [ { "type": "text", "content": "hello" } ] } ]`
		body := marshal(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "omp"), kv(semconv.TermaUserIDKey, "user-a")}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{{
				Name:       "chat",
				Attributes: []*commonpb.KeyValue{kv("session.id", "s1"), kv("gen_ai.input.messages", prettyMsg)},
			}}}},
		}}})
		out, tl := r.filterQueued(Traces, body, Policy{User: "user-a", UserAccount: accountA, IncludePrompts: true, IncludeToolContent: false}, proj)
		if tl.withheld != 0 || len(tl.unclassified) != 0 {
			t.Fatalf("pretty-printed text-only message inflated withholding tally: %+v", tl)
		}
		if &out[0] == &body[0] {
			t.Fatal("expected re-marshal for canonicalized message JSON")
		}
	})

	t.Run("strips_unknown_protobuf_fields_and_key_strindex_on_user_attr", func(t *testing.T) {
		unknown := protowire.AppendTag(nil, 99, protowire.BytesType)
		unknown = protowire.AppendString(unknown, "SMUGGLED_FIELD")
		uKV := kv(semconv.TermaUserIDKey, "user-a")
		uKV.ProtoReflect().SetUnknown(unknown)
		body := marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
			Resource:  &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "claude-code"), uKV}},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", "s1")}}}}},
		}}})
		out, _ := r.filterQueued(Logs, body, Policy{User: "user-a", UserAccount: accountA}, proj)
		if bytes.Contains(out, []byte("SMUGGLED_FIELD")) {
			t.Fatalf("unknown field on user attribute survived restamp: %q", out)
		}
		if &out[0] == &body[0] {
			t.Fatal("expected re-marshal when unknown fields were stripped from user attribute")
		}

		idxKV := &commonpb.KeyValue{Key: semconv.TermaUserIDKey, KeyStrindex: 7, Value: strValue("user-a")}
		bodyIdx := marshal(&logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
			Resource:  &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("service.name", "claude-code"), idxKV}},
			ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{Attributes: []*commonpb.KeyValue{kv("session.id", "s1")}}}}},
		}}})
		outIdx, _ := r.filterQueued(Logs, bodyIdx, Policy{User: "user-a", UserAccount: accountA}, proj)
		if &outIdx[0] == &bodyIdx[0] {
			t.Fatal("expected re-marshal when KeyStrindex was nonzero on user attribute")
		}
		var got logspb.LogsData
		if err := proto.Unmarshal(outIdx, &got); err != nil {
			t.Fatal(err)
		}
		for _, a := range got.ResourceLogs[0].Resource.Attributes {
			if a.GetKey() == semconv.TermaUserIDKey && a.GetKeyStrindex() != 0 {
				t.Fatalf("KeyStrindex = %d, want 0", a.GetKeyStrindex())
			}
		}
	})
}

func TestWithholdSkillSourceOrderAndEmptyFirstMatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		attrs       []*commonpb.KeyValue
		prompts     bool
		toolContent bool
		wantKept    bool
	}{
		{
			name: "source_after_name_with_preceding_drop",
			attrs: []*commonpb.KeyValue{
				kv("gen_ai.prompt", "dropped"),
				kv(semconv.TermaSkillNameKey, "my-skill"),
				kv(semconv.TermaSkillSourceKey, semconv.TermaSkillSourcePrompt),
			},
			prompts:     true,
			toolContent: false,
			wantKept:    true,
		},
		{
			name: "source_before_name_with_preceding_drop",
			attrs: []*commonpb.KeyValue{
				kv("gen_ai.tool.call.arguments", "dropped"),
				kv(semconv.TermaSkillSourceKey, semconv.TermaSkillSourcePrompt),
				kv(semconv.TermaSkillNameKey, "my-skill"),
			},
			prompts:     true,
			toolContent: false,
			wantKept:    true,
		},
		{
			name: "empty_first_source_wins_over_later_tool_source",
			attrs: []*commonpb.KeyValue{
				kv(semconv.TermaSkillSourceKey, ""),
				kv(semconv.TermaSkillNameKey, "my-skill"),
				kv(semconv.TermaSkillSourceKey, semconv.TermaSkillSourceTool),
			},
			prompts:     false,
			toolContent: true,
			wantKept:    false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := testRules.withholdAttrs(tc.attrs, tc.prompts, tc.toolContent, false, nil, map[string]int{})
			got := attr(out, semconv.TermaSkillNameKey) != ""
			if got != tc.wantKept {
				t.Fatalf("skill name kept=%v, want %v (out=%v)", got, tc.wantKept, out)
			}
		})
	}
}

func TestAgentPrecedenceWithMultipleMarkerKeys(t *testing.T) {
	t.Parallel()
	ru := compose(nil, []shape.Capturer{
		testCapturer{shape.CaptureRules{Marker: "<FIRST>", MarkerKeys: []string{"k.first", "k.shared"}}},
		testCapturer{shape.CaptureRules{Marker: "<SECOND>", MarkerKeys: []string{"k.second", "k.shared"}}},
	})
	for _, tc := range []struct {
		name       string
		attrs      []*commonpb.KeyValue
		wantMarker string
	}{
		{"later_attr_has_higher_precedence_agent", []*commonpb.KeyValue{kv("k.second", "1"), kv("k.first", "1")}, "<FIRST>"},
		{"shared_key_picks_first_agent", []*commonpb.KeyValue{kv("k.shared", "1")}, "<FIRST>"},
		{"second_only", []*commonpb.KeyValue{kv("k.second", "1")}, "<SECOND>"},
		{"no_match", []*commonpb.KeyValue{kv("k.other", "1")}, defaultMarker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker, _ := ru.markerAndPrincipal(tc.attrs)
			if marker != tc.wantMarker {
				t.Fatalf("marker = %q, want %q", marker, tc.wantMarker)
			}
		})
	}
}

type testCapturer struct{ r shape.CaptureRules }

func (c testCapturer) CaptureRules() shape.CaptureRules { return c.r }

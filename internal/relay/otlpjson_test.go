package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestHexIDsToBase64ConvertsOTLPIDs(t *testing.T) {
	t.Parallel()
	const (
		traceHex  = "0102030405060708090a0b0c0d0e0f10"
		spanHex   = "AABBCCDD00112233"
		parentHex = "fedcba9876543210"
	)
	raw := []byte(`{
		"resourceSpans": [{
			"scopeSpans": [{
				"spans": [{
					"name": "chat",
					"traceId" : "` + traceHex + `",
					"spanId": "` + spanHex + `",
					"parentSpanId"	:
						"` + parentHex + `",
					"links": [{"traceId":"` + traceHex + `","spanId":"` + parentHex + `"}]
				}]
			}]
		}]
	}`)
	got := hexIDsToBase64(raw)
	var td tracepb.TracesData
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(got, &td); err != nil {
		t.Fatalf("protojson.Unmarshal(%s): %v", got, err)
	}
	sp := td.ResourceSpans[0].ScopeSpans[0].Spans[0]
	wantTrace, _ := hex.DecodeString(traceHex)
	wantSpan, _ := hex.DecodeString(spanHex)
	wantParent, _ := hex.DecodeString(parentHex)
	if !bytes.Equal(sp.TraceId, wantTrace) {
		t.Errorf("TraceId = %x, want %x", sp.TraceId, wantTrace)
	}
	if !bytes.Equal(sp.SpanId, wantSpan) {
		t.Errorf("SpanId = %x, want %x", sp.SpanId, wantSpan)
	}
	if !bytes.Equal(sp.ParentSpanId, wantParent) {
		t.Errorf("ParentSpanId = %x, want %x", sp.ParentSpanId, wantParent)
	}
	if len(sp.Links) != 1 || !bytes.Equal(sp.Links[0].TraceId, wantTrace) || !bytes.Equal(sp.Links[0].SpanId, wantParent) {
		t.Errorf("Links = %+v", sp.Links)
	}

	logRaw := []byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"traceId":"` + traceHex + `","spanId":"` + spanHex + `"}]}]}]}`)
	var ld logspb.LogsData
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(hexIDsToBase64(logRaw), &ld); err != nil {
		t.Fatalf("protojson logs: %v", err)
	}
	lr := ld.ResourceLogs[0].ScopeLogs[0].LogRecords[0]
	if !bytes.Equal(lr.TraceId, wantTrace) || !bytes.Equal(lr.SpanId, wantSpan) {
		t.Errorf("log IDs = (%x, %x), want (%x, %x)", lr.TraceId, lr.SpanId, wantTrace, wantSpan)
	}
}

func TestHexIDsToBase64EdgeCases(t *testing.T) {
	t.Parallel()
	const hex16 = "0102030405060708"
	const hex32 = "0102030405060708090a0b0c0d0e0f10"
	raw16, _ := hex.DecodeString(hex16)
	raw32, _ := hex.DecodeString(hex32)
	b64_16 := base64.StdEncoding.EncodeToString(raw16)
	b64_32 := base64.StdEncoding.EncodeToString(raw32)

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "escaped_quotes_inside_string_untouched",
			in:   `{"msg":"seen \"traceId\": \"` + hex32 + `\" here","traceId":"` + hex32 + `"}`,
			want: `{"msg":"seen \"traceId\": \"` + hex32 + `\" here","traceId":"` + b64_32 + `"}`,
		},
		{
			name: "escaped_backslash_before_closing_quote",
			in:   `{"path":"C:\\dir\\","spanId":"` + hex16 + `"}`,
			want: `{"path":"C:\\dir\\","spanId":"` + b64_16 + `"}`,
		},
		{
			name: "nested_object_under_id_key_still_scans_inner_id",
			in:   `{"traceId":{"spanId":"` + hex16 + `"},"parentSpanId":["` + hex16 + `",{"traceId":"` + hex32 + `"}]}`,
			want: `{"traceId":{"spanId":"` + b64_16 + `"},"parentSpanId":["` + hex16 + `",{"traceId":"` + b64_32 + `"}]}`,
		},
		{
			name: "id_name_as_value_or_array_element_untouched",
			in:   `{"key":"traceId","value":{"stringValue":"` + hex32 + `"},"arr":["spanId","` + hex16 + `"]}`,
			want: `{"key":"traceId","value":{"stringValue":"` + hex32 + `"},"arr":["spanId","` + hex16 + `"]}`,
		},
		{
			name: "non_id_keys_ending_in_Id_untouched",
			in:   `{"toolId":"` + hex16 + `","myTraceId":"` + hex32 + `","spanIdExtra":"` + hex16 + `"}`,
			want: `{"toolId":"` + hex16 + `","myTraceId":"` + hex32 + `","spanIdExtra":"` + hex16 + `"}`,
		},
		{
			name: "invalid_hex_and_wrong_lengths_untouched",
			in:   `{"traceId":"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz","spanId":"01020304050607zz","parentSpanId":"01020304"}`,
			want: `{"traceId":"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz","spanId":"01020304050607zz","parentSpanId":"01020304"}`,
		},
		{
			name: "already_base64_untouched",
			in:   `{"traceId":"` + b64_32 + `","spanId":"` + b64_16 + `"}`,
			want: `{"traceId":"` + b64_32 + `","spanId":"` + b64_16 + `"}`,
		},
		{
			name: "utf8_before_id_key",
			in:   `{"prompt":"こんにちは 🚀","traceId":"` + hex32 + `"}`,
			want: `{"prompt":"こんにちは 🚀","traceId":"` + b64_32 + `"}`,
		},
		{
			name: "unterminated_string_returns_input",
			in:   `{"traceId":"` + hex32,
			want: `{"traceId":"` + hex32,
		},
		{
			name: "trailing_backslash_returns_input",
			in:   `{"traceId":"abc\`,
			want: `{"traceId":"abc\`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := []byte(tc.in)
			got := hexIDsToBase64(in)
			if string(got) != tc.want {
				t.Fatalf("hexIDsToBase64(%s)\n got %s\nwant %s", tc.in, got, tc.want)
			}
			if json.Valid(in) && !json.Valid(got) {
				t.Fatalf("valid JSON became invalid: %s", got)
			}
		})
	}
}

func TestHexIDsToBase64ZeroCopyFastPath(t *testing.T) {
	t.Parallel()
	inputs := [][]byte{
		[]byte(`{"resourceMetrics":[{"scopeMetrics":[]}]}`),
		[]byte(`{"toolId":"0102030405060708","other":"value"}`),
		[]byte(`{"traceId":"AQIDBAUGBwgJCgsMDQ4PEA=="}`),
		[]byte(`{"traceId":"not-hex-at-all!!"}`),
	}
	for _, in := range inputs {
		got := hexIDsToBase64(in)
		if len(got) != len(in) || &got[0] != &in[0] {
			t.Errorf("hexIDsToBase64(%s) allocated a copy instead of returning the input slice", in)
		}
	}
}

func TestDecodeJSONHandlesSurrogatesAndUnicodeEscapedIDs(t *testing.T) {
	t.Parallel()
	r := newRelay(Options{Dir: t.TempDir(), Token: token})
	const (
		traceHex = "0102030405060708090a0b0c0d0e0f10"
		spanHex  = "aabbccdd00112233"
	)
	wantTrace, _ := hex.DecodeString(traceHex)
	wantSpan, _ := hex.DecodeString(spanHex)

	t.Run("unpaired_utf16_surrogate_replaced_with_fffd", func(t *testing.T) {
		body := []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"chat","traceId":"` + traceHex + `","spanId":"` + spanHex + `","attributes":[{"key":"session.id","value":{"stringValue":"s1"}},{"key":"gen_ai.output.messages","value":{"stringValue":"cut \ud83d emoji"}}]}]}]}]}`)
		parts, _, err := r.decode(Traces, body, true, time.Time{}, r.currentIndex())
		if err != nil {
			t.Fatalf("decode failed on unpaired surrogate: %v", err)
		}
		p := parts["s1"]
		if p == nil {
			t.Fatalf("missing session s1 in %v", parts)
		}
		sp := p.msg.(*tracepb.TracesData).ResourceSpans[0].ScopeSpans[0].Spans[0]
		if !bytes.Equal(sp.TraceId, wantTrace) || !bytes.Equal(sp.SpanId, wantSpan) {
			t.Fatalf("IDs = (%x, %x), want (%x, %x)", sp.TraceId, sp.SpanId, wantTrace, wantSpan)
		}
		if got := attr(sp.Attributes, "gen_ai.output.messages"); got != "cut \ufffd emoji" {
			t.Fatalf("message = %q, want %q", got, "cut \ufffd emoji")
		}
	})

	t.Run("invalid_raw_utf8_replaced_with_fffd", func(t *testing.T) {
		body := append([]byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"chat","traceId":"`+traceHex+`","spanId":"`+spanHex+`","attributes":[{"key":"session.id","value":{"stringValue":"s1"}},{"key":"prompt","value":{"stringValue":"bad `), 0xff)
		body = append(body, []byte(` byte"}}]}]}]}]}`)...)
		parts, _, err := r.decode(Traces, body, true, time.Time{}, r.currentIndex())
		if err != nil {
			t.Fatalf("decode failed on invalid utf8: %v", err)
		}
		sp := parts["s1"].msg.(*tracepb.TracesData).ResourceSpans[0].ScopeSpans[0].Spans[0]
		if got := attr(sp.Attributes, "prompt"); got != "bad \ufffd byte" {
			t.Fatalf("prompt = %q, want %q", got, "bad \ufffd byte")
		}
	})

	t.Run("unicode_escaped_id_key_and_hex_value", func(t *testing.T) {
		body := []byte(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"name":"chat","\u0074raceId":"\u0030102030405060708090a0b0c0d0e0f10","spanId":"\u0061abbccdd00112233","attributes":[{"key":"session.id","value":{"stringValue":"s1"}}]}]}]}]}`)
		parts, _, err := r.decode(Traces, body, true, time.Time{}, r.currentIndex())
		if err != nil {
			t.Fatalf("decode failed on escaped IDs: %v", err)
		}
		sp := parts["s1"].msg.(*tracepb.TracesData).ResourceSpans[0].ScopeSpans[0].Spans[0]
		if !bytes.Equal(sp.TraceId, wantTrace) || !bytes.Equal(sp.SpanId, wantSpan) {
			t.Fatalf("IDs = (%x, %x), want (%x, %x)", sp.TraceId, sp.SpanId, wantTrace, wantSpan)
		}
	})

	t.Run("invalid_json_still_rejected", func(t *testing.T) {
		if _, _, err := r.decode(Traces, []byte(`{"resourceSpans":[`), true, time.Time{}, r.currentIndex()); err == nil {
			t.Fatal("decode accepted invalid JSON")
		}
	})
}

package delivery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type customStringer struct{ s string }

func (c customStringer) String() string { return c.s }

func referenceEncodeLogs(o *otlpSender, events []spool.Event) ([]byte, error) {
	records := make([]map[string]any, 0, len(events))
	for _, e := range events {
		attrs := attrsOf(e.Attrs)
		if e.SessionID != "" {
			attrs = append([]otlpAttr{attrOf(semconv.SessionIDKey, e.SessionID)}, attrs...)
		}
		ns := strconv.FormatInt(e.Time.UnixNano(), 10)
		record := map[string]any{
			"timeUnixNano":         ns,
			"observedTimeUnixNano": ns,
			"severityNumber":       severityInfo,
			"severityText":         severityText,
			"eventName":            e.Name,
			"body":                 map[string]string{"stringValue": e.Name},
			"attributes":           attrs,
		}
		if spool.ValidTraceID(e.TraceID) {
			record["traceId"] = e.TraceID
		}
		records = append(records, record)
	}
	resource := []otlpAttr{
		attrOf(semconv.ServiceNameKey, serviceName),
		attrOf(semconv.ServiceVersionKey, o.Version),
		attrOf(semconv.MiradorProjectIDKey, o.ProjectID),
		attrOf(semconv.TermaSchemaVersionKey, semconv.SchemaVersion),
	}
	if o.UserID != "" {
		resource = append(resource, attrOf(semconv.TermaUserIDKey, o.UserID))
	}
	payload := map[string]any{
		"resourceLogs": []map[string]any{{
			"resource": map[string]any{"attributes": resource},
			"scopeLogs": []map[string]any{{
				"scope":      map[string]string{"name": serviceName, "version": o.Version},
				"logRecords": records,
			}},
		}},
	}
	return marshalPlain(payload)
}

func marshalPlain(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), err
}

func TestAppendJSONStringMatchesStdlib(t *testing.T) {
	t.Parallel()
	cases := []string{
		"",
		"plain ascii 0123456789",
		`quotes " and \ backslash`,
		"<script>&amp;</script>",
		"\x00\x01\x07\b\t\n\x0b\f\r\x0e\x1f\x7f",
		"unicode: 日本語 🚀 café \ufffd",
		"line\u2028sep\u2029para",
		string([]byte{0xff, 0xfe, 0x80, 'a', 0xc3, 0x28, 0xe2, 0x80, 0x28, 0xf0, 0x28, 0x8c, 0xbc}),
	}
	allBytes := make([]byte, 256)
	for i := range 256 {
		allBytes[i] = byte(i)
	}
	cases = append(cases, string(allBytes))

	for i, s := range cases {
		want, err := marshalPlain(s)
		if err != nil {
			t.Fatalf("case %d marshal failed: %v", i, err)
		}
		got := appendJSONString(nil, s)
		if !bytes.Equal(got, want) {
			t.Fatalf("case %d mismatch:\n got=%s\nwant=%s", i, got, want)
		}
	}
}

func TestEncodeLogsMatchesReferenceAcrossAllTypes(t *testing.T) {
	t.Parallel()
	wideNested := make(map[string]any, 80)
	for i := range 80 {
		wideNested[fmt.Sprintf("k_%02d", 79-i)] = map[string]any{
			"z": i,
			"a": fmt.Sprintf("v<%d>&\"\\\n\u2028\u2029", i),
		}
	}

	var nilAnySlice []any
	var nilStrSlice []string
	var nilMapSlice []map[string]any
	var nilMap map[string]any

	events := []spool.Event{
		{
			Time:      time.Date(2026, 12, 9, 10, 11, 12, 123456789, time.UTC),
			Name:      `terma.commit <"special">&`,
			SessionID: "sess-1\u2028\t",
			TraceID:   "ae2a5e6f8e0168ae5ec2efa2c8772b02",
			Attrs: map[string]any{
				"nil_val":           nil,
				"str_plain":         "hello",
				"str_escapes":       "\x00\b\f\n\r\t\"\\<>&\u2028\u2029" + string([]byte{0xff, 0xfe}),
				"str_utf8":          "東京 🎉",
				"bool_true":         true,
				"bool_false":        false,
				"int_zero":          0,
				"int_neg":           -42,
				"int_max":           math.MaxInt,
				"int64_min":         int64(math.MinInt64),
				"int64_max":         int64(math.MaxInt64),
				"uint_default":      uint(77),
				"uint64_default":    uint64(18446744073709551615),
				"int32_default":     int32(-9),
				"float32_default":   float32(1.5),
				"stringer_default":  customStringer{s: "custom<&>"},
				"float_zero":        0.0,
				"float_neg_zero":    math.Copysign(0, -1),
				"float_int":         float64(12345),
				"float_min_int64":   float64(math.MinInt64),
				"float_max_lt_2p63": math.Nextafter(1<<63, 0),
				"float_frac":        3.141592653589793,
				"float_tiny":        1e-9,
				"float_huge":        1e25,
				"float_smallest":    math.SmallestNonzeroFloat64,
				"float_max":         math.MaxFloat64,
				"slice_any_nil":     nilAnySlice,
				"slice_any_empty":   []any{},
				"slice_any_mixed":   []any{nil, "x", true, 1, int64(2), 2.5, []string{"nested"}, map[string]any{"b": 2, "a": 1}},
				"slice_str_nil":     nilStrSlice,
				"slice_str_empty":   []string{},
				"slice_str_vals":    []string{"<a>", "\"b\"", "\u2029"},
				"slice_map_nil":     nilMapSlice,
				"slice_map_empty":   []map[string]any{},
				"slice_map_vals":    []map[string]any{{"z": 1, "a": "ok"}, {}},
				"map_nil":           nilMap,
				"map_empty":         map[string]any{},
				"map_wide_nested":   wideNested,
			},
		},
		{
			Time:    time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC),
			Name:    "terma.empty",
			TraceID: "00000000000000000000000000000000",
		},
		{
			Time:    time.Time{},
			Name:    "terma.zero",
			TraceID: "not-hex",
			Attrs:   map[string]any{},
		},
	}

	senders := []*otlpSender{
		{Version: "1.2.3", ProjectID: "proj_1", UserID: "usr_1"},
		{Version: "v<dev>&\"", ProjectID: "proj\u2028", UserID: ""},
	}

	for si, sender := range senders {
		for _, batch := range [][]spool.Event{nil, {}, events} {
			gotBytes, err := sender.encodeLogs(batch)
			if err != nil {
				t.Fatalf("sender %d encodeLogs failed: %v", si, err)
			}
			wantBytes, err := referenceEncodeLogs(sender, batch)
			if err != nil {
				t.Fatalf("sender %d referenceEncodeLogs failed: %v", si, err)
			}

			var gotAny, wantAny any
			if err := json.Unmarshal(gotBytes, &gotAny); err != nil {
				t.Fatalf("sender %d encodeLogs produced invalid JSON: %v\n%s", si, err, gotBytes)
			}
			if err := json.Unmarshal(wantBytes, &wantAny); err != nil {
				t.Fatalf("sender %d reference invalid JSON: %v", si, err)
			}
			if !reflect.DeepEqual(gotAny, wantAny) {
				t.Fatalf("sender %d parity mismatch:\n got=%s\nwant=%s", si, gotBytes, wantBytes)
			}

			var gotStruct, wantStruct struct {
				ResourceLogs []struct {
					Resource struct {
						Attributes []otlpAttr `json:"attributes"`
					} `json:"resource"`
					ScopeLogs []struct {
						LogRecords []struct {
							Attributes []otlpAttr `json:"attributes"`
						} `json:"logRecords"`
					} `json:"scopeLogs"`
				} `json:"resourceLogs"`
			}
			if err := json.Unmarshal(gotBytes, &gotStruct); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(wantBytes, &wantStruct); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotStruct, wantStruct) {
				t.Fatalf("sender %d attribute ordering mismatch", si)
			}
		}
	}
}

func TestEncodeLogsOutOfRangeFloatUsesDoubleValue(t *testing.T) {
	t.Parallel()
	sender := &otlpSender{Version: "1.0.0", ProjectID: "p1"}
	vals := map[string]float64{
		"two_pow_63": float64(1 << 63),
		"two_pow_64": math.Ldexp(1, 64),
		"below_min":  -float64(1<<63) - 2048,
	}
	attrs := make(map[string]any, len(vals))
	for k, v := range vals {
		attrs[k] = v
	}
	raw, err := sender.encodeLogs([]spool.Event{{
		Time:  time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
		Name:  "terma.float.range",
		Attrs: attrs,
	}})
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []struct {
					Attributes []otlpAttr `json:"attributes"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	got := map[string]otlpValue{}
	for _, a := range payload.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Attributes {
		got[a.Key] = a.Value
	}
	for k, want := range vals {
		v := got[k]
		if v.Int != nil || v.Double == nil || *v.Double != want {
			t.Fatalf("%s encoded as %+v, want doubleValue=%v", k, v, want)
		}
	}
}

func TestEncodeLogsRejectsNaNAndInf(t *testing.T) {
	t.Parallel()
	sender := &otlpSender{Version: "1.0.0", ProjectID: "p1"}
	badValues := []any{
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
		map[string]any{"nested": math.NaN()},
		[]any{1, math.Inf(1)},
		[]map[string]any{{"k": math.Inf(-1)}},
	}
	for i, val := range badValues {
		_, err := sender.encodeLogs([]spool.Event{{
			Time:  time.Now(),
			Name:  "bad",
			Attrs: map[string]any{"a": "ok", "bad": val, "z": "later"},
		}})
		if err == nil {
			t.Fatalf("case %d (%v): expected error for unsupported float", i, val)
		}
	}
}

func TestEncodeLogsIsDeterministic(t *testing.T) {
	t.Parallel()
	attrs := make(map[string]any, 40)
	for i := range 40 {
		attrs[fmt.Sprintf("attr_%02d", i)] = map[string]any{
			"b": i,
			"a": fmt.Sprintf("v-%d", i),
			"c": []any{i, float64(i) + 0.25},
		}
	}
	sender := &otlpSender{Version: "1.0.0", ProjectID: "p1", UserID: "u1"}
	ev := []spool.Event{{
		Time:      time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
		Name:      "terma.commit",
		SessionID: "s1",
		TraceID:   "ae2a5e6f8e0168ae5ec2efa2c8772b02",
		Attrs:     attrs,
	}}
	first, err := sender.encodeLogs(ev)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		next, err := sender.encodeLogs(ev)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, next) {
			t.Fatalf("iteration %d produced different JSON bytes", i)
		}
	}
}

func FuzzAppendJSONString(f *testing.F) {
	f.Add("")
	f.Add(`hello "world" \ <>&`)
	f.Add("\x00\b\f\n\r\t\x1f\x7f\u2028\u2029")
	f.Add(string([]byte{0xff, 0xfe, 0x80, 0xc3, 0x28}))
	f.Fuzz(func(t *testing.T, s string) {
		want, err := marshalPlain(s)
		if err != nil {
			t.Fatalf("json.Marshal(%q): %v", s, err)
		}
		got := appendJSONString(nil, s)
		if !bytes.Equal(got, want) {
			t.Fatalf("mismatch for %q:\n got=%s\nwant=%s", s, got, want)
		}
	})
}

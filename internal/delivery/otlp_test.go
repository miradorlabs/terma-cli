package delivery

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type otlpAttr struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}

type otlpValue struct {
	String *string     `json:"stringValue,omitempty"`
	Int    *string     `json:"intValue,omitempty"`
	Double *float64    `json:"doubleValue,omitempty"`
	Bool   *bool       `json:"boolValue,omitempty"`
	Array  *otlpValues `json:"arrayValue,omitempty"`
	KVList *otlpKVList `json:"kvlistValue,omitempty"`
}

type otlpValues struct {
	Values []otlpValue `json:"values"`
}

type otlpKVList struct {
	Values []otlpAttr `json:"values"`
}

func attrOf(key string, v any) otlpAttr {
	return otlpAttr{Key: key, Value: valueOf(v)}
}

func attrsOf(attrs map[string]any) []otlpAttr {
	out := make([]otlpAttr, 0, len(attrs))
	for _, k := range slices.Sorted(maps.Keys(attrs)) {
		out = append(out, attrOf(k, attrs[k]))
	}
	return out
}

func valueOf(v any) otlpValue {
	var a otlpValue
	switch x := v.(type) {
	case nil:
	case string:
		a.String = &x
	case bool:
		a.Bool = &x
	case int:
		s := strconv.Itoa(x)
		a.Int = &s
	case int64:
		s := strconv.FormatInt(x, 10)
		a.Int = &s
	case float64:
		if x == float64(int64(x)) {
			s := strconv.FormatInt(int64(x), 10)
			a.Int = &s
		} else {
			a.Double = &x
		}
	case []any:
		a.Array = arrayOf(x)
	case []string:
		a.Array = arrayOf(x)
	case []map[string]any:
		a.Array = arrayOf(x)
	case map[string]any:
		a.KVList = &otlpKVList{Values: attrsOf(x)}
	default:
		s := fmt.Sprint(v)
		a.String = &s
	}
	return a
}

func arrayOf[T any](items []T) *otlpValues {
	values := make([]otlpValue, 0, len(items))
	for _, item := range items {
		values = append(values, valueOf(item))
	}
	return &otlpValues{Values: values}
}

func TestOTLPSenderEncodesTheRecord(t *testing.T) {
	t.Parallel()
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	s, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const trace = "ae2a5e6f8e0168ae5ec2efa2c8772b02"
	for _, e := range []spool.Event{
		{Name: "terma.commit", SessionID: "s1", TraceID: trace, Attrs: map[string]any{
			"ids":   []string{"s1", "s2"},
			"stats": []map[string]any{{"path": "a.go", "lines_added": 2}},
			"args":  map[string]any{"cmd": "ls", "flags": []any{"-l"}},
			"count": 3,
		}},
		{Name: "terma.session.end", TraceID: "not-a-trace"},
	} {
		if err := s.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	sender := &otlpSender{Endpoint: srv.URL, APIKey: "k", ProjectID: "p1", Version: "v1", HTTP: srv.Client()}
	if res := s.Flush(context.Background(), sender, spool.FlushOptions{Force: true, Now: time.Now()}); res.Err != nil {
		t.Fatal(res.Err)
	}

	var payload struct {
		ResourceLogs []struct {
			Resource struct {
				Attributes []otlpAttr `json:"attributes"`
			} `json:"resource"`
			ScopeLogs []struct {
				LogRecords []struct {
					EventName  string     `json:"eventName"`
					TraceID    string     `json:"traceId"`
					Attributes []otlpAttr `json:"attributes"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	resource := map[string]string{}
	for _, a := range payload.ResourceLogs[0].Resource.Attributes {
		resource[a.Key] = *a.Value.String
	}
	if resource[semconv.TermaSchemaVersionKey] != semconv.SchemaVersion || resource[semconv.MiradorProjectIDKey] != "p1" || resource[semconv.ServiceVersionKey] != "v1" {
		t.Fatalf("resource = %v", resource)
	}
	records := payload.ResourceLogs[0].ScopeLogs[0].LogRecords
	if len(records) != 2 || records[0].EventName != "terma.commit" || records[0].TraceID != trace || records[1].TraceID != "" {
		t.Fatalf("records = %+v", records)
	}
	attrs := map[string]otlpValue{}
	for _, a := range records[0].Attributes {
		attrs[a.Key] = a.Value
	}
	if _, ok := attrs["event.name"]; ok {
		t.Error("event.name is sent as an attribute")
	}
	if *attrs[semconv.SessionIDKey].String != "s1" || *attrs["count"].Int != "3" {
		t.Errorf("scalars = %+v", attrs)
	}
	strs := func(v otlpValue) []string {
		var out []string
		for _, item := range v.Array.Values {
			out = append(out, *item.String)
		}
		return out
	}
	if got := strs(attrs["ids"]); !reflect.DeepEqual(got, []string{"s1", "s2"}) {
		t.Errorf("ids = %v", got)
	}
	stat := attrs["stats"].Array.Values[0].KVList.Values
	if len(stat) != 2 || stat[0].Key != "lines_added" || *stat[0].Value.Int != "2" || stat[1].Key != "path" || *stat[1].Value.String != "a.go" {
		t.Errorf("stats = %+v", stat)
	}
	args := attrs["args"].KVList.Values
	if len(args) != 2 || args[0].Key != "cmd" || *args[0].Value.String != "ls" || !reflect.DeepEqual(strs(args[1].Value), []string{"-l"}) {
		t.Errorf("args = %+v", args)
	}
}

func TestFlushKeepsEventsASignInPageAnsweredFor(t *testing.T) {
	t.Parallel()
	s, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(spool.Event{Name: "terma.commit"}); err != nil {
		t.Fatal(err)
	}
	var portal atomic.Bool
	portal.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if portal.Load() {
			w.Header().Set("Content-Type", "text/html; charset=UTF-8")
			_, _ = io.WriteString(w, "<!DOCTYPE html><html><body>Sign in to use this network</body></html>")
		}
	}))
	defer srv.Close()
	sender := &otlpSender{Endpoint: srv.URL, APIKey: "test-key"}
	if res := s.Flush(context.Background(), sender, spool.FlushOptions{Force: true}); res.Err == nil || res.Sent != 0 {
		t.Fatalf("a sign-in page counted as delivery: %+v", res)
	}
	if n, _, err := s.Pending(); err != nil || n != 1 {
		t.Fatalf("queue after a sign-in page: n=%d err=%v, want the event kept", n, err)
	}
	portal.Store(false)
	if res := s.Flush(context.Background(), sender, spool.FlushOptions{Force: true}); res.Err != nil || res.Sent != 1 {
		t.Fatalf("flush once the network answers: %+v", res)
	}
}

func TestFlushStalledHTTPAllowsAppendAndRetainsQueue(t *testing.T) {
	s, _ := hookruntest.OpenSpool(t.TempDir())
	if err := s.Append(spool.Event{Name: "first"}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	result := make(chan spool.Result, 1)
	go func() {
		result <- s.Flush(context.Background(), &otlpSender{Endpoint: srv.URL, APIKey: "test-key"}, spool.FlushOptions{Timeout: 500 * time.Millisecond})
	}()
	select {
	case <-entered:
	case res := <-result:
		t.Fatalf("flush returned before reaching endpoint: %+v", res)
	case <-time.After(3 * time.Second):
		t.Fatal("sender never reached endpoint")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.AppendContext(ctx, spool.Event{Name: "during-send"}); err != nil {
		t.Fatalf("network delivery blocked append: %v", err)
	}
	select {
	case res := <-result:
		if !errors.Is(res.Err, context.DeadlineExceeded) || res.Sent != 0 {
			t.Fatalf("flush result: %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("flush ignored its deadline")
	}
	if s.NextAttempt().IsZero() {
		t.Fatal("failed delivery must back off")
	}
	var names []string
	res := s.Flush(context.Background(), spool.SenderFunc(func(_ context.Context, events []spool.Event) ([]spool.Event, error) {
		for _, e := range events {
			names = append(names, e.Name)
		}
		return nil, nil
	}), spool.FlushOptions{Force: true})
	if res.Err != nil || strings.Join(names, ",") != "first,during-send" {
		t.Fatalf("retry lost/reordered events: %+v names=%v", res, names)
	}
	if n, _, err := s.Pending(); err != nil || n != 0 {
		t.Fatalf("queue after retry: n=%d err=%v", n, err)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestOTLPSenderGzipsOnlyForTerma(t *testing.T) {
	t.Parallel()
	events := []spool.Event{{Name: "terma.commit", SessionID: "s1", Attrs: map[string]any{"ids": strings.Repeat("abcdefgh ", 400)}}}
	for endpoint, want := range map[string]string{config.DefaultOTLPURL: "gzip", "https://collector.example": ""} {
		sender := &otlpSender{Endpoint: endpoint, APIKey: "k", ProjectID: "p1"}
		plain, err := sender.encodeLogs(events)
		if err != nil {
			t.Fatal(err)
		}
		sender.HTTP = &http.Client{Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
			if got := req.Header.Get("Content-Encoding"); got != want {
				t.Errorf("%s: Content-Encoding %q, want %q", endpoint, got, want)
			}
			body := io.Reader(req.Body)
			if want == "gzip" {
				if body, err = gzip.NewReader(req.Body); err != nil {
					return nil, err
				}
			}
			if got, _ := io.ReadAll(body); !bytes.Equal(got, plain) {
				t.Errorf("%s: the server decodes %d bytes, want the %d encoded", endpoint, len(got), len(plain))
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})}
		if _, err := sender.Send(t.Context(), events); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIngestErrorRewordsRefusedAccess(t *testing.T) {
	for reason, want := range map[string]string{
		"ORG_NOT_ACCESSIBLE": "otlp ingest returned 403: you do not have access (ORG_NOT_ACCESSIBLE)",
		"PROJECT_NOT_FOUND":  "otlp ingest returned 403: Terma could not find it (PROJECT_NOT_FOUND)",
		"OTHER":              "otlp ingest returned 403: Terma could not tell which account this is",
	} {
		if got := (&IngestError{Status: http.StatusForbidden, Reason: reason, Detail: "missing project identity"}).Error(); got != want {
			t.Errorf("%s: %q, want %q", reason, got, want)
		}
	}
}

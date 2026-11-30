package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetricspb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
)

const (
	KindText   = "text"
	KindNumber = "number"
	KindBool   = "bool"
	KindList   = "list"
	KindMap    = "map"
	KindBytes  = "bytes"
)

type FieldRow struct {
	Harness  string    `json:"harness"`
	Version  string    `json:"version"`
	Surface  string    `json:"surface"`
	Key      string    `json:"key"`
	Kinds    []string  `json:"kinds"`
	Class    string    `json:"class,omitempty"`
	Kept     []string  `json:"kept,omitempty"`
	Platform string    `json:"platform"`
	Terma    string    `json:"terma,omitempty"`
	At       time.Time `json:"at"`
}

func Withheld(class string, kinds, kept []string) bool {
	return class == "unclassified" && slices.ContainsFunc(kinds, func(k string) bool { return !slices.Contains(kept, k) })
}

type CensusRun struct {
	Harness  string `json:"harness"`
	Version  string `json:"version"`
	Scenario string `json:"scenario"`
	Failed   bool   `json:"failed,omitempty"`
	Platform string `json:"platform"`
}

var censusRuns = map[[3]string]*CensusRun{}

func TakesCensus(t *testing.T, b Binary) {
	t.Helper()
	t.Cleanup(func() {
		if t.Skipped() && !t.Failed() {
			return
		}
		fieldsMu.Lock()
		defer fieldsMu.Unlock()
		scenario, _, _ := strings.Cut(t.Name(), "/")
		k := [3]string{b.Harness, b.Version, scenario}
		if censusRuns[k] == nil {
			censusRuns[k] = &CensusRun{Harness: b.Harness, Version: b.Version, Scenario: scenario, Platform: runtime.GOOS + "/" + runtime.GOARCH}
		}
		censusRuns[k].Failed = censusRuns[k].Failed || t.Failed()
	})
}

type fieldID struct{ harness, version, surface, key string }

type seenField struct {
	kinds map[string]bool
	query classQuery
}

var (
	fieldsMu  sync.Mutex
	fieldSeen = map[fieldID]*seenField{}
)

func ObserveFields(b Binary, requests []ExportRequest) {
	fieldsMu.Lock()
	defer fieldsMu.Unlock()
	seeAt := func(site, event, surface string, kvs []*commonpb.KeyValue) {
		for _, kv := range kvs {
			id := fieldID{b.Harness, b.Version, surface, kv.GetKey()}
			if fieldSeen[id] == nil {
				fieldSeen[id] = &seenField{kinds: map[string]bool{}, query: classQuery{Site: site, Event: event, Key: kv.GetKey()}}
			}
			fieldSeen[id].kinds[kindOf(kv.GetValue())] = true
		}
	}
	see := func(surface string, kvs []*commonpb.KeyValue) { seeAt("record", "", surface, kvs) }
	resource := func(r *resourcepb.Resource) bool {
		for _, kv := range r.GetAttributes() {
			if kv.GetKey() == "service.name" && TermaService(kv.GetValue().GetStringValue()) {
				return false
			}
		}
		seeAt("resource", "", "resource", r.GetAttributes())
		return true
	}
	for _, req := range requests {
		switch m := req.Payload.(type) {
		case *collogspb.ExportLogsServiceRequest:
			for _, rl := range m.GetResourceLogs() {
				if !resource(rl.GetResource()) {
					continue
				}
				for _, sl := range rl.GetScopeLogs() {
					see("scope", sl.GetScope().GetAttributes())
					for _, lr := range sl.GetLogRecords() {
						event := ""
						for _, kv := range lr.GetAttributes() {
							if kv.GetKey() == "event.name" {
								event = kv.GetValue().GetStringValue()
							}
						}
						if event == "" {
							event = withoutLine(lr.GetEventName())
						}
						if event == "" {
							event = "(scope " + sl.GetScope().GetName() + ")"
						}
						see("logs/"+event, lr.GetAttributes())
					}
				}
			}
		case *coltracepb.ExportTraceServiceRequest:
			for _, rs := range m.GetResourceSpans() {
				if !resource(rs.GetResource()) {
					continue
				}
				for _, ss := range rs.GetScopeSpans() {
					see("scope", ss.GetScope().GetAttributes())
					for _, sp := range ss.GetSpans() {
						name := SpanSurface(sp.GetName(), sp.GetAttributes())
						see("traces/"+name, sp.GetAttributes())
						for _, ev := range sp.GetEvents() {
							event := withoutLine(ev.GetName())
							seeAt("event", event, "traces/"+name+"/events/"+event, ev.GetAttributes())
						}
						for _, l := range sp.GetLinks() {
							see("traces/"+name+"/links", l.GetAttributes())
						}
					}
				}
			}
		case *colmetricspb.ExportMetricsServiceRequest:
			for _, rm := range m.GetResourceMetrics() {
				if !resource(rm.GetResource()) {
					continue
				}
				for _, sm := range rm.GetScopeMetrics() {
					see("scope", sm.GetScope().GetAttributes())
					for _, mt := range sm.GetMetrics() {
						surface := "metrics/" + mt.GetName()
						see := func(surface string, kvs []*commonpb.KeyValue) { seeAt("metric", mt.GetName(), surface, kvs) }
						exemplars := func(es []*metricspb.Exemplar) {
							for _, e := range es {
								see(surface+"/exemplars", e.GetFilteredAttributes())
							}
						}
						for _, p := range mt.GetSum().GetDataPoints() {
							see(surface, p.GetAttributes())
							exemplars(p.GetExemplars())
						}
						for _, p := range mt.GetGauge().GetDataPoints() {
							see(surface, p.GetAttributes())
							exemplars(p.GetExemplars())
						}
						for _, p := range mt.GetHistogram().GetDataPoints() {
							see(surface, p.GetAttributes())
							exemplars(p.GetExemplars())
						}
						for _, p := range mt.GetExponentialHistogram().GetDataPoints() {
							see(surface, p.GetAttributes())
							exemplars(p.GetExemplars())
						}
						for _, p := range mt.GetSummary().GetDataPoints() {
							see(surface, p.GetAttributes())
						}
					}
				}
			}
		}
	}
}

func TermaService(name string) bool { return name == "terma-cli" || name == "terma-relay" }

func SpanSurface(name string, attrs []*commonpb.KeyValue) string {
	for _, kv := range attrs {
		if kv.GetKey() == "gen_ai.operation.name" {
			if op := kv.GetValue().GetStringValue(); op != "" && strings.HasPrefix(name, op+" ") {
				return op + " {target}"
			}
		}
	}
	return withoutLine(name)
}

func withoutLine(name string) string {
	i := strings.LastIndexByte(name, ':')
	if i < 0 || i == len(name)-1 {
		return name
	}
	for _, c := range name[i+1:] {
		if c < '0' || c > '9' {
			return name
		}
	}
	return name[:i]
}

func kindOf(v *commonpb.AnyValue) string {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_IntValue, *commonpb.AnyValue_DoubleValue:
		return KindNumber
	case *commonpb.AnyValue_BoolValue:
		return KindBool
	case *commonpb.AnyValue_ArrayValue:
		return KindList
	case *commonpb.AnyValue_KvlistValue:
		return KindMap
	case *commonpb.AnyValue_BytesValue:
		return KindBytes
	case *commonpb.AnyValue_StringValue:
		s := x.StringValue
		if s == "true" || s == "false" {
			return KindBool
		}
		if s == "" || len(s) > 32 {
			return KindText
		}
		if _, err := strconv.ParseFloat(s, 64); err == nil && !strings.ContainsAny(s, "xXpPiInN_") {
			return KindNumber
		}
	}
	return KindText
}

func WriteFields(dir, terma string) error {
	fieldsMu.Lock()
	rows := make([]FieldRow, 0, len(fieldSeen))
	now := time.Now().UTC()
	platform, version := runtime.GOOS+"/"+runtime.GOARCH, Version(terma)
	queries := map[classQuery]bool{}
	asked := make([]classQuery, 0, len(fieldSeen))
	for id, f := range fieldSeen {
		rows = append(rows, FieldRow{Harness: id.harness, Version: id.version, Surface: id.surface, Key: id.key,
			Kinds: slices.Sorted(maps.Keys(f.kinds)), Platform: platform, Terma: version, At: now})
		asked = append(asked, f.query)
		queries[f.query] = true
	}
	runs := make([]CensusRun, 0, len(censusRuns))
	for _, r := range censusRuns {
		runs = append(runs, *r)
	}
	fieldsMu.Unlock()
	path := filepath.Join(dir, "fields.json")
	for _, p := range []string{path, filepath.Join(dir, "census.json")} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if len(runs) > 0 {
		sort.Slice(runs, func(i, j int) bool {
			a, b := runs[i], runs[j]
			return a.Harness+"\x00"+a.Version+"\x00"+a.Scenario < b.Harness+"\x00"+b.Version+"\x00"+b.Scenario
		})
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		data, err := json.MarshalIndent(runs, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "census.json"), append(data, '\n'), 0o644); err != nil {
			return err
		}
	}
	if len(rows) == 0 {
		return nil
	}
	verdicts, err := classify(terma, slices.Collect(maps.Keys(queries)))
	if err != nil {
		return fmt.Errorf("classify the census with %s: %w", terma, err)
	}
	for i := range rows {
		v := verdicts[asked[i]]
		rows[i].Class = v.Class
		if v.Class == "unclassified" {
			rows[i].Kept = v.Kept
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		return a.Harness+"\x00"+a.Version+"\x00"+a.Surface+"\x00"+a.Key < b.Harness+"\x00"+b.Version+"\x00"+b.Surface+"\x00"+b.Key
	})
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

type classQuery struct {
	Site  string `json:"site"`
	Event string `json:"event,omitempty"`
	Key   string `json:"key"`
}

type verdict struct {
	Class string   `json:"class"`
	Kept  []string `json:"kept"`
}

func classify(terma string, queries []classQuery) (map[classQuery]verdict, error) {
	in, err := json.Marshal(queries)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(terma, "relay", "classify")
	cmd.Stdin = bytes.NewReader(in)
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var verdicts []verdict
	if err := json.Unmarshal(out, &verdicts); err != nil {
		return nil, err
	}
	if len(verdicts) != len(queries) {
		return nil, fmt.Errorf("%d verdicts for %d keys", len(verdicts), len(queries))
	}
	byQuery := make(map[classQuery]verdict, len(queries))
	for i, q := range queries {
		byQuery[q] = verdicts[i]
	}
	return byQuery, nil
}

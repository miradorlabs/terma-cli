package relay

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func readBody(req *http.Request) ([]byte, error) {
	var rd io.Reader = http.MaxBytesReader(nil, req.Body, maxBody)
	if strings.EqualFold(req.Header.Get("Content-Encoding"), "gzip") {
		zr, err := gzip.NewReader(rd)
		if err != nil {
			return nil, err
		}
		defer func() { _ = zr.Close() }()
		rd = io.LimitReader(zr, maxBody+1)
	}
	body, err := io.ReadAll(rd)
	if err == nil && len(body) > maxBody {
		err = fmt.Errorf("export larger than %d bytes", maxBody)
	}
	return body, err
}

func (r *Relay) decode(s Signal, body []byte, isJSON bool, cutoff time.Time, idx *laneIndex) (map[string]*part, int, error) {
	unmarshal := proto.Unmarshal
	if isJSON {
		body = hexIDsToBase64(body)
		opts := protojson.UnmarshalOptions{DiscardUnknown: true}
		unmarshal = func(b []byte, m proto.Message) error {
			if err := opts.Unmarshal(b, m); err == nil {
				return nil
			}
			clean, err := sanitizeJSONForProto(b)
			if err != nil {
				return err
			}
			return opts.Unmarshal(clean, m)
		}
	}
	learn := func(traceID, session string, claimed bool) { r.learnTraceIn(idx, traceID, session, claimed) }
	known := func(traceID string) (string, bool) { return r.traceOfIn(idx, traceID) }
	switch s {
	case Logs:
		var m logspb.LogsData
		if err := unmarshal(body, &m); err != nil {
			return nil, 0, err
		}
		n := dropBeforeLane(&m, cutoff)
		return r.rules.splitLogs(&m, learn), n, nil
	case Traces:
		var m tracepb.TracesData
		if err := unmarshal(body, &m); err != nil {
			return nil, 0, err
		}
		n := dropBeforeLane(&m, cutoff)
		return r.rules.splitTraces(&m, learn, known), n, nil
	default:
		var m metricspb.MetricsData
		if err := unmarshal(body, &m); err != nil {
			return nil, 0, err
		}
		n := dropBeforeLane(&m, cutoff)
		return r.rules.splitMetrics(&m), n, nil
	}
}

package history

import (
	"fmt"
	"strings"
	"testing"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestOversizedLogsPreserveCorrelationIDs(t *testing.T) {
	rl, sl := truncEnvelope()
	lr := &logspb.LogRecord{Body: truncStr(`{"prompt":"` + strings.Repeat("a", 2<<20) + `"}`)}
	id := strings.Repeat("a", 64)
	for _, k := range []string{semconv.SessionIDKey, "conversation.id", "thread.id", "thread_id", semconv.GenAIToolCallIDKey, semconv.TermaAgentIDKey, semconv.TermaAgentParentIDKey, semconv.TermaSessionParentIDKey, semconv.TermaMessageIDKey, semconv.TermaTurnIDKey} {
		lr.Attributes = append(lr.Attributes, truncKV(k, id))
	}
	got, ok := fitLogRecord(rl, sl, lr, 2048, nil)
	if !ok || singleLogSize(rl, sl, got) > 2048 {
		t.Fatal("record did not fit")
	}
	for _, attr := range lr.Attributes {
		if truncAttr(got.Attributes, attr.Key).GetStringValue() != id {
			t.Errorf("cut %s", attr.Key)
		}
	}
	if _, ok := fitLogRecord(rl, sl, lr, 256, nil); ok {
		t.Fatal("fit by corrupting identity")
	}
}

func BenchmarkFitManyLeaves(b *testing.B) {
	rl, sl := truncEnvelope()
	lr := &logspb.LogRecord{}
	for i := range 2000 {
		lr.Attributes = append(lr.Attributes, truncKV(fmt.Sprint(i), strings.Repeat("x", 256)))
	}
	for b.Loop() {
		if _, ok := fitLogRecord(rl, sl, lr, 140000, nil); !ok {
			b.Fatal("did not fit")
		}
	}
}

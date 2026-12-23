package relay

import (
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func agentReply(sessionKey, session, event string) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv(semconv.TermaGuideIDKey, "forged"), kv(semconv.TermaGuideSourceKey, "forged")}},
		ScopeLogs: []*logspb.ScopeLogs{{LogRecords: []*logspb.LogRecord{{
			Attributes: []*commonpb.KeyValue{kv("event.name", event), kv(sessionKey, session)},
		}}}},
	}}}
}

type forwardedGuide struct {
	id, source string
	version    *commonpb.AnyValue
	sources    int
}

func (u *upstream) guidesByEvent(t *testing.T) map[string]forwardedGuide {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[string]forwardedGuide{}
	for _, req := range u.requests {
		var m logspb.LogsData
		if req.path != "/v1/logs" || proto.Unmarshal(req.body, &m) != nil {
			continue
		}
		for _, rl := range m.ResourceLogs {
			g := forwardedGuide{id: attr(rl.Resource.Attributes, semconv.TermaGuideIDKey), source: attr(rl.Resource.Attributes, semconv.TermaGuideSourceKey)}
			for _, a := range rl.Resource.Attributes {
				switch a.Key {
				case semconv.TermaGuideVersionKey:
					g.version = a.Value
				case semconv.TermaGuideSourceKey:
					g.sources++
				}
			}
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					out[attr(lr.Attributes, "event.name")] = g
				}
			}
		}
	}
	return out
}

func TestRelayStampsTheSessionsDeliveredGuideOnAgentReplies(t *testing.T) {
	t.Parallel()
	u := newUpstream(t)
	f := newFixture()
	f.claim("claude-s", claim.Claim{ProjectID: "p1", Tool: "claude-code"})
	f.claim("codex-s", claim.Claim{ProjectID: "p1", Tool: "codex"})
	f.claim("bare-s", claim.Claim{ProjectID: "p1", Tool: "claude-code"})
	f.guides = map[string]Guide{
		"claude-s": {ID: "default", Version: 10, Source: semconv.TermaGuideSourceServer},
		"codex-s":  {ID: "team", Version: 3, Source: semconv.TermaGuideSourceEmbedded},
	}
	r, srv := f.relay(t, u, allPolicies(u))
	for _, m := range []*logspb.LogsData{
		agentReply("session.id", "claude-s", "claude_code.api_request"),
		agentReply("conversation.id", "codex-s", "codex.sse_event"),
		agentReply("session.id", "bare-s", "claude_code.user_prompt"),
	} {
		postProto(t, srv, "/v1/logs", m)
	}
	waitFor(t, func() bool { return r.Stats().Snapshot().Counters["forwarded.logs"] == 3 })
	got := u.guidesByEvent(t)
	for event, want := range map[string]struct {
		id, source string
		version    int64
	}{
		"claude_code.api_request": {"default", semconv.TermaGuideSourceServer, 10},
		"codex.sse_event":         {"team", semconv.TermaGuideSourceEmbedded, 3},
	} {
		g, ok := got[event]
		if !ok {
			t.Fatalf("%s not forwarded: %v", event, got)
		}
		v, isInt := g.version.GetValue().(*commonpb.AnyValue_IntValue)
		if g.id != want.id || g.source != want.source || g.sources != 1 || !isInt || v.IntValue != want.version {
			t.Errorf("%s guide = %+v, want %+v", event, g, want)
		}
	}
	if g := got["claude_code.user_prompt"]; g.id != "" || g.source != "" || g.version != nil {
		t.Errorf("a session with no delivered guide carries %+v", g)
	}
}

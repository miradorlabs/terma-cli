package relay

import (
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func TestATraceKeyedLogFromAProcessThatCollectsNothingIsDropped(t *testing.T) {
	t.Parallel()
	for name, routed := range map[string]Routed{
		"sent to the only project at once":   {Outcome: Send, Queued: Queued{Enrollment: "enr_default", Project: "proj_default", Account: accountA, Kind: "unknown"}},
		"held for a claim, then the default": {Outcome: Hold, Why: WhyUnknown, Queued: Queued{Enrollment: "enr_default", Project: "proj_default", Account: accountA, Kind: "unknown"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Now().UTC().Truncate(time.Second)
			routedCalls := 0
			router := &stubRouter{active: true, unknownPers: true, routeFn: func(Record) Routed { routedCalls++; return routed }}
			r := newRelay(Options{
				Dir: t.TempDir(), Now: func() time.Time { return now }, Hold: time.Hour, TraceHold: time.Hour,
				SignIn: &testSignIn{account: accountA}, Router: router,
				Lookup: func(session string, _ time.Time) (claim.Claim, bool) {
					if session != "s_not_collected" {
						return claim.Claim{}, false
					}
					return claim.Claim{PIDs: []int{4242}, Profile: "default", Account: accountA, Tool: "codex"}, true
				},
			})
			runRelay(t, r)
			r.learnProcess(4242, "s_not_collected")
			p := &part{signal: Logs, msg: &logspb.LogsData{}, records: 1, pid: 4242, session: tracePrefix + "0102030405060708090a0b0c0d0e0f10",
				account: accountA, arrived: now, startAt: now, endAt: now, idx: r.currentIndex()}
			v := r.decideTeams(p.session, p)
			if !v.final || v.why != whyNotCollected || routedCalls != 0 {
				t.Fatalf("verdict = %+v after %d routings; want the log dropped as not collected before any project is chosen", v, routedCalls)
			}
		})
	}
}

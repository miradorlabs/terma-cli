package history

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestRefusedDiscoveryBlockIsNotADeferredRetry(t *testing.T) {
	t.Parallel()
	f := agents.HistoryFile{SourceSystem: "claude", SessionID: "s1"}
	for _, tc := range []struct {
		state routing.ProjectState
		want  int
	}{
		{routing.Suspended, 1},
		{routing.Refused, 0},
	} {
		sum := newSummary(false)
		p := &routePlanner{sum: &sum, resumableByRoute: map[string]map[string]bool{}, held: map[string]*heldRoute{}}
		rs := segSummary{skipReason: SkipProjectBlockedPrefix + string(tc.state)}
		rs.target.Project.EnrollmentID = "enr-b"
		p.noteUnrouted(f, SessionKey(f.SourceSystem, f.SessionID), rs)
		if sum.RetryableDiscoveryBlocked != tc.want || len(sum.DeferredItems) != tc.want {
			t.Errorf("%s: retryable=%d deferred=%d, want %d", tc.state, sum.RetryableDiscoveryBlocked, len(sum.DeferredItems), tc.want)
		}
		if sum.SkippedSegments[rs.skipReason] != 1 {
			t.Errorf("%s: skipped segments = %v, want the segment counted", tc.state, sum.SkippedSegments)
		}
	}
}

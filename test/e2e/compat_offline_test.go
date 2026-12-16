package e2e

import "testing"

func TestBlockedCompatibilityCheckOffline(t *testing.T) {
	for _, tc := range []struct {
		failed, skipped bool
		blocked, want   string
	}{
		{true, false, "Terma setup failed", "not run"},
		{false, true, "Driver unavailable", "not run"},
		{true, false, "", "fail"},
		{false, false, "", "pass"},
	} {
		if got := checkResult(tc.failed, tc.skipped, tc.blocked); got != tc.want {
			t.Errorf("check %+v = %q", tc, got)
		}
	}
}

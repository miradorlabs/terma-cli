package api

import (
	"testing"
	"time"
)

func TestRetryAfterParsingRejectsSignsAndJunkAndClampsOverflow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		header string
		want   time.Duration
	}{
		{"", 0},
		{"   ", 0},
		{"0", 0},
		{"-5", 0},
		{"+5", 0},
		{"1.5", 0},
		{"10s", 0},
		{"abc", 0},
		{"99999999999999999999999999abc", 0},
		{"1", time.Second},
		{" 45 ", 45 * time.Second},
		{"000000000000000000000007", 7 * time.Second},
		{"59", 59 * time.Second},
		{"61", time.Minute},
		{"9223372036854775807", time.Minute},
		{"60", time.Minute},
		{"120", time.Minute},
		{"99999999999999999999999999", time.Minute},
	}
	for _, tc := range cases {
		if got := retryAfter(tc.header); got != tc.want {
			t.Errorf("retryAfter(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

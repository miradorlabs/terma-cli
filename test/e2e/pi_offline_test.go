package e2e

import (
	"testing"
	"time"
)

// PiSession's choice of the start a run announced: only a start later than every one seen
// before the run is new, and of two the earlier is the run's.
func TestStartAfter(t *testing.T) {
	at := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	start := func(session string, d time.Duration) Event {
		return Event{Name: "terma.session.start", SessionID: session, Time: at.Add(d)}
	}
	earlier := start("earlier", 0)
	for _, c := range []struct {
		name   string
		events []Event
		want   string
	}{
		{"the earlier start in the spool and on the receiver", []Event{earlier, earlier}, ""},
		{"only the earlier start", []Event{earlier}, ""},
		{"a later start", []Event{earlier, earlier, start("run", time.Millisecond)}, "run"},
		{"two later starts", []Event{earlier, start("second", 2*time.Millisecond), start("run", time.Millisecond), earlier}, "run"},
		{"the same session announced again", []Event{earlier, start("earlier", time.Millisecond)}, "earlier"},
	} {
		got, ok := startAfter(c.events, earlier.Time)
		if ok != (c.want != "") || got.SessionID != c.want {
			t.Errorf("%s: startAfter = %q, %v; want %q", c.name, got.SessionID, ok, c.want)
		}
	}
}

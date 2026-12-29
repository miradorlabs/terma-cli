package doctor

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const OutboxLossWindow = 14 * 24 * time.Hour

var outboxLosses = []struct{ reason, what string }{
	{"outbox_full", "because the outbox was full"},
	{"outbox_write_failed", "that could not be written to disk (is it full?)"},
	{"outbox_expired", "older than it keeps them"},
	{"policy_timeout", "claimed for a project whose policy or key the relay couldn't read within 15 minutes"},
	{"signed_out", "collected while signed out"},
	{"unreadable", "collected while the sign-in could not be read"},
	{"turn_ended", "model calls in turns that ended before a hook of theirs read them"},
	{"no_destination", "with no routed destination"},
}

func OutboxCheck(r Relay) Check {
	var lost []string
	known := map[string]bool{}
	for _, l := range outboxLosses {
		known[l.reason] = true
		if n := r.OutboxLosses[l.reason]; n > 0 {
			lost = append(lost, fmt.Sprintf("%d %s", n, l.what))
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(r.OutboxLosses)) {
		if n := r.OutboxLosses[reason]; n > 0 && !known[reason] {
			lost = append(lost, fmt.Sprintf("%d lost as %s", n, reason))
		}
	}
	detail := "terma dropped records it could not send: " + strings.Join(lost, ", ")
	if !r.OutboxLossAt.IsZero() {
		detail += "; the last at " + r.OutboxLossAt.Local().Format("2006-01-02 15:04")
	}
	fix := ""
	switch {
	case r.OutboxLosses["outbox_full"]+r.OutboxLosses["outbox_expired"] > 0:
		fix = "terma setup"
	case r.OutboxLosses["signed_out"] > 0:
		fix = "terma login"
	}
	return Check{Status: Warn, Detail: detail, Fix: fix}
}

func (r Relay) lostRecently() bool {
	for _, n := range r.OutboxLosses {
		if n > 0 {
			return time.Since(r.OutboxLossAt) < OutboxLossWindow
		}
	}
	return false
}

func relayFacts(p Probes) Relay {
	if p.Relay == nil {
		return Relay{}
	}
	return p.Relay()
}

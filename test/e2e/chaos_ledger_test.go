//go:build !windows

package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type chaosRecord struct{ session, kind, key string }

type chaosAccepted struct {
	at   time.Time
	said string
}

type chaosLedger struct {
	mu        sync.Mutex
	expected  map[chaosRecord]chaosAccepted
	hooks     []time.Duration
	commits   int
	stampDue  int
	unstamped []string
	gaveUp    int
}

func (l *chaosLedger) expect(r chaosRecord, at time.Time, said string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expected[r] = chaosAccepted{at, said}
}

func (l *chaosLedger) hookRan(took time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hooks = append(l.hooks, took)
}

func (l *chaosLedger) committed(due, stamped bool, what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.commits++
	if due {
		l.stampDue++
		if !stamped {
			l.unstamped = append(l.unstamped, what)
		}
	}
}

func (l *chaosLedger) exportGaveUp() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gaveUp++
}

func (l *chaosLedger) hookTimes() (n int, p99, slowest time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.hooks) == 0 {
		return 0, 0, 0
	}
	sorted := slices.Sorted(slices.Values(l.hooks))
	return len(sorted), sorted[len(sorted)*99/100], sorted[len(sorted)-1]
}

type chaosDelivery struct {
	missing    []chaosRecord
	signedOut  int
	expected   int
	duplicated int
	misrouted  []string
}

func (c *chaosRun) delivery() chaosDelivery {
	seen := map[chaosRecord]int{}
	var d chaosDelivery
	for _, l := range c.sb.Receiver.Logs() {
		session := l.Attrs["session.id"]
		name, _, named := strings.Cut(session, "-")
		if named {
			owner := c.cloud.owner(l.Authorization)
			if owner == nil || owner.name != name || owner.project != l.Project {
				d.misrouted = append(d.misrouted, fmt.Sprintf("%s of %s went to project %s with %s's token", l.EventName, session, l.Project, ownerName(owner)))
			}
		}
		if l.Resource["service.name"] == "claude-code" {
			seen[chaosRecord{session, chaosRelayRecord, l.Attrs["request_id"]}]++
			continue
		}
		if l.EventName != chaosHookFiles {
			seen[chaosRecord{session, l.EventName, ""}]++
			continue
		}
		var paths []string
		_ = json.Unmarshal([]byte(l.Attrs["terma.files.paths"]), &paths)
		for _, p := range paths {
			seen[chaosRecord{session, chaosHookFiles, p}]++
		}
	}
	for _, s := range c.sb.Receiver.Spans() {
		seen[chaosRecord{s.Attrs["session.id"], chaosRelaySpan, s.Attrs["request_id"]}]++
	}
	c.ledger.mu.Lock()
	defer c.ledger.mu.Unlock()
	d.expected = len(c.ledger.expected)
	for r, accepted := range c.ledger.expected {
		switch n := seen[r]; {
		case n == 0 && c.whileSignedOut(accepted.at):
			d.signedOut++
		case n == 0:
			d.missing = append(d.missing, r)
		case n > 1:
			d.duplicated++
		}
	}
	slices.SortFunc(d.missing, func(a, b chaosRecord) int {
		return c.ledger.expected[a].at.Compare(c.ledger.expected[b].at)
	})
	return d
}

func ownerName(u *chaosUser) string {
	if u == nil {
		return "nobody"
	}
	return u.name
}

func (c *chaosRun) declaredLosses() map[string]int {
	declared := map[string]int{}
	files, _ := filepath.Glob(filepath.Join(c.sb.TermaConfig, "spool", "losses", "*.jsonl"))
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			continue
		}
		for lines := bufio.NewScanner(f); lines.Scan(); {
			var loss struct {
				Reason string `json:"reason"`
				Count  int    `json:"count"`
			}
			if json.Unmarshal(lines.Bytes(), &loss) == nil {
				declared[loss.Reason] += loss.Count
			}
		}
		_ = f.Close()
	}
	return declared
}

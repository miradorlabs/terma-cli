package e2e

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

type Event struct {
	Time      time.Time      `json:"time"`
	Name      string         `json:"name"`
	SessionID string         `json:"session_id"`
	TraceID   string         `json:"trace_id"`
	Attrs     map[string]any `json:"attrs"`
	Account   string         `json:"account"`
}

func (sb *Sandbox) Spool() []Event {
	f, err := os.Open(filepath.Join(sb.TermaConfig, "spool", "events-v2.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

func (sb *Sandbox) Events(name, session string) []Event {
	var out []Event
	for _, e := range sb.Spool() {
		if e.Name == name && (session == "" || e.SessionID == session) {
			out = append(out, e)
		}
	}
	for _, l := range sb.Receiver.Logs() {
		if l.Resource["service.name"] != "terma-cli" || l.EventName != name {
			continue
		}
		if session != "" && l.Attrs["session.id"] != session {
			continue
		}
		e := Event{Time: l.Time, Name: name, SessionID: l.Attrs["session.id"], TraceID: l.TraceID, Attrs: map[string]any{}}
		for k, v := range l.Attrs {
			if k != "session.id" {
				e.Attrs[k] = v
			}
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out
}

func (sb *Sandbox) WaitEvents(name, session string, timeout time.Duration) []Event {
	deadline := time.Now().Add(timeout)
	for {
		if evs := sb.Events(name, session); len(evs) > 0 || time.Now().After(deadline) {
			return evs
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func listAttr(v any) []string {
	var items []any
	switch x := v.(type) {
	case []any:
		items = x
	case string:
		if json.Unmarshal([]byte(x), &items) != nil {
			return nil
		}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

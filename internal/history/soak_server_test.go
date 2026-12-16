//go:build soak

package history

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type soakReq struct {
	path     string
	project  string
	start    time.Time
	end      time.Time
	wire     int
	decoded  int
	hash     [32]byte
	duplicat bool
}

type soakServer struct {
	mu          sync.Mutex
	srv         *httptest.Server
	ends        [][]byte
	reqs        []soakReq
	seen        map[[32]byte]int
	posts       int
	post404     int
	gets        int
	legacyOnly  bool
	held        func(id string) bool
	heldAll     bool
	otlpPlan    []string
	holdingPlan []string
}

func newSoakServer() *soakServer {
	s := &soakServer{seen: map[[32]byte]int{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

func (s *soakServer) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ends = nil
	s.reqs, s.seen = nil, map[[32]byte]int{}
	s.posts, s.post404, s.gets = 0, 0, 0
	s.legacyOnly, s.held, s.heldAll, s.otlpPlan, s.holdingPlan = false, nil, false, nil, nil
}

func (s *soakServer) next(plan *[]string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(*plan) == 0 {
		return ""
	}
	step := (*plan)[0]
	*plan = (*plan)[1:]
	return step
}

func soakFault(w http.ResponseWriter, step string) bool {
	switch step {
	case "drop":
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return true
			}
		}
		w.WriteHeader(http.StatusBadGateway)
		return true
	case "html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<html><body>Sign in to the hotel Wi-Fi</body></html>")
		return true
	}
	return false
}

func (s *soakServer) handle(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	switch {
	case ReviewBuild && r.URL.Path == endPath:
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) < endLength || len(body) != endLength+int(body[17]) || body[0] != 2 {
			w.WriteHeader(400)
			return
		}
		s.mu.Lock()
		s.ends = append(s.ends, body)
		s.mu.Unlock()
		w.Header().Set(reviewHeader, "2")
		w.WriteHeader(204)
	case r.URL.Path == otlpLogsPath || r.URL.Path == otlpTracesPath:
		if ReviewBuild && r.Header.Get(reviewHeader) != "" {
			w.Header().Set(reviewHeader, "2")
			w.Header().Set(sessionHeader, "1")
		}
		if soakFault(w, s.next(&s.otlpPlan)) {
			_, _ = io.Copy(io.Discard, r.Body)
			return
		}
		raw, err := io.ReadAll(r.Body)
		end := time.Now()
		if err != nil {
			return
		}
		body := raw
		if r.Header.Get("Content-Encoding") == "gzip" {
			if zr, zerr := gzip.NewReader(bytes.NewReader(raw)); zerr == nil {
				body, _ = io.ReadAll(zr)
			}
		}
		h := sha256.Sum256(body)
		s.mu.Lock()
		s.seen[h]++
		s.reqs = append(s.reqs, soakReq{path: r.URL.Path, project: r.Header.Get(sendas.ProjectHeader), start: start, end: end, wire: len(raw), decoded: len(body), hash: h, duplicat: s.seen[h] > 1})
		s.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPost && r.URL.Path == aiSessionsHoldingsPath:
		if soakFault(w, s.next(&s.holdingPlan)) {
			return
		}
		s.mu.Lock()
		s.posts++
		legacy, held, every := s.legacyOnly, s.held, s.heldAll
		if legacy {
			s.post404++
		}
		s.mu.Unlock()
		if legacy {
			http.NotFound(w, r)
			return
		}
		var req struct {
			SessionIDs []string `json:"session_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.SessionIDs) == 0 {
			http.Error(w, `{"error":{"code":"INVALID_ARGUMENT","message":"bad"}}`, http.StatusBadRequest)
			return
		}
		out := []map[string]string{}
		for _, id := range req.SessionIDs {
			if every {
				for _, src := range []string{"claude", "codex", "copilot", "opencode", "antigravity"} {
					out = append(out, map[string]string{"source_system": src, "session_id": id})
				}
			} else if held != nil && held(id) {
				out = append(out, map[string]string{"source_system": "claude", "session_id": id})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"holdings": out, "project_id": soakProject(r)})
	case r.Method == http.MethodGet && r.URL.Path == aiSessionsPath:
		s.mu.Lock()
		s.gets++
		held := s.held
		s.mu.Unlock()
		var sessions []map[string]any
		for clause := range strings.SplitSeq(r.URL.Query().Get("filter"), " OR ") {
			id := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(clause), `session_id="`), `"`)
			if held != nil && held(id) {
				sessions = append(sessions, map[string]any{"source_system": "claude", "session_id": id})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"project_id": soakProject(r),
			"sessions":   append([]map[string]any{}, sessions...),
			"pagination": map[string]any{"page": 1, "per_page": 200, "total": len(sessions), "total_pages": 1},
		})
	default:
		http.NotFound(w, r)
	}
}

type soakTraffic struct {
	Requests   int
	Duplicates int
	WireBytes  int64
	Decoded    int64
	First      time.Time
	Last       time.Time
	MaxBodyDur time.Duration
	LastStart  time.Time
	BeforeLast int64
	ByProject  map[string]int64
	Posts      int
	Post404    int
	Gets       int
}

func (s *soakServer) traffic(after time.Time) soakTraffic {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := soakTraffic{ByProject: map[string]int64{}, Posts: s.posts, Post404: s.post404, Gets: s.gets}
	for _, r := range s.reqs {
		if r.start.Before(after) {
			continue
		}
		t.Requests++
		if r.duplicat {
			t.Duplicates++
		}
		t.WireBytes += int64(r.wire)
		t.Decoded += int64(r.decoded)
		t.ByProject[r.project] += int64(r.wire)
		if t.First.IsZero() || r.start.Before(t.First) {
			t.First = r.start
		}
		if r.end.After(t.Last) {
			t.Last = r.end
		}
		t.MaxBodyDur = max(t.MaxBodyDur, r.end.Sub(r.start))
		if r.start.After(t.LastStart) {
			t.LastStart = r.start
		}
	}
	for _, r := range s.reqs {
		if !r.start.Before(after) && r.start.Before(t.LastStart) {
			t.BeforeLast += int64(r.wire)
		}
	}
	return t
}

func (s *soakServer) wireSoFar() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for _, r := range s.reqs {
		n += int64(r.wire)
	}
	return n
}

func soakProject(r *http.Request) string {
	if p := r.Header.Get(sendas.ProjectHeader); p != "" {
		return p
	}
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer sk-")
}

func (s *soakServer) heldEnds() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ReviewBuild {
		return len(s.ends) == 0
	}
	want := map[string]int{"claude": 3000, "codex": 3000, "copilot": 2000, "opencode": 1500}
	for _, b := range s.ends {
		start := 18 + int(b[17])
		name := string(b[18:start])
		expected, ok := want[name]
		if !ok || binary.BigEndian.Uint32(b[start:]) != 0 || binary.BigEndian.Uint32(b[start+24:]) != uint32(expected) {
			return false
		}
		delete(want, name)
	}
	return len(want) == 0
}

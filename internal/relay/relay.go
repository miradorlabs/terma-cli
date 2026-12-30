package relay

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/httpconn"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const DefaultHold = 2 * time.Minute

const DefaultTraceHold = 30 * time.Minute

const maxBody = 16 << 20

type Policy struct {
	Endpoint           string
	Key                string
	IncludePrompts     bool
	IncludeToolContent bool
	Signals            []string
	RequireClaim       bool
	Unadmitted         bool
	User               string
	UserAccount        string
	Account            string
}

func (pol Policy) resolvedFor(lane string) bool {
	return pol.Key != "" || pol.Account == "" || !auth.ValidAccountKey(lane) || pol.Account == lane
}

var ErrNoKey = errors.New("no key for this project on this machine")

type SignIn interface {
	sendas.SignIn
	Lane() (account string, generation uint64)
}

const ProjectHeader = sendas.ProjectHeader

type Relay struct {
	opts         Options
	hookLossesMu sync.Mutex
	rules        *rules
	stats        *Stats
	cache        lookupCache

	deliverMu sync.Mutex

	mu         sync.Mutex
	held       map[string][]heldPart
	heldN      int
	policyLost int
	heldBytes  int
	index      *laneIndex
	outbox     outbox
	senders    map[route]*sender
	lastSeen   time.Time
	projectState
	inflight        int
	refusing        bool
	wg              sync.WaitGroup
	sendCtx         context.Context
	cancelSend      context.CancelFunc
	stopping        chan struct{}
	lossMu          sync.Mutex
	unwritten       lossGroup
	lossFileMu      sync.Mutex
	unreadableRetry time.Duration
	unreadableAt    time.Time
	lanes           laneState
	testAfterJudge  func()
}

func New(opts Options) *Relay {
	opts.Hold = cmp.Or(opts.Hold, DefaultHold)
	opts.TraceHold = cmp.Or(opts.TraceHold, max(DefaultTraceHold, opts.Hold))
	if opts.Lookup == nil {
		opts.Lookup = func(string, time.Time) (claim.Claim, bool) { return claim.Claim{}, false }
	}
	if opts.Resolve == nil {
		opts.Resolve = func(claim.Claim) (Policy, error) { return Policy{}, ErrNoKey }
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{
			Transport:     httpconn.New(),
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	opts.HeartbeatEvery = cmp.Or(opts.HeartbeatEvery, DefaultHeartbeatEvery)
	opts.Grace = cmp.Or(opts.Grace, 5*time.Second)
	sendCtx, cancel := context.WithCancel(context.Background())
	r := &Relay{
		opts:            opts,
		rules:           compose(opts.Correlators, opts.Capturers),
		stats:           newStats(opts.HistoryBackfill),
		cache:           lookupCache{claims: map[string]cachedClaim{}, policies: map[string]cachedPolicy{}, guides: map[string]cachedGuide{}},
		held:            map[string][]heldPart{},
		index:           newLaneIndex(),
		senders:         map[route]*sender{},
		outbox:          outbox{dir: opts.Dir},
		lastSeen:        opts.Now(),
		sendCtx:         sendCtx,
		cancelSend:      cancel,
		stopping:        make(chan struct{}),
		unreadableRetry: unreadableRetry,
		projectState:    newProjectState(),
	}
	r.seedLane()
	return r
}

func (r *Relay) Stats() *Stats { return r.stats }

func (r *Relay) warnf(format string, args ...any) {
	if r.opts.Warnf != nil {
		r.opts.Warnf(format, args...)
	}
	if r.opts.Logf != nil {
		r.opts.Logf(format, args...)
	}
}

func (r *Relay) Handler() http.Handler {
	mux := r.routes()
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if rest, ok := r.pathToken(req.URL.Path); ok {
			req = req.Clone(req.Context())
			req.URL.Path = rest
			req.URL.RawPath = ""
			req.Header.Set("Authorization", "Bearer "+r.opts.Token)
		}
		mux.ServeHTTP(w, req)
	})
}

func (r *Relay) pathToken(path string) (string, bool) {
	if r.opts.Token == "" {
		return "", false
	}
	first, rest, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !ok || subtle.ConstantTimeCompare([]byte(first), []byte(r.opts.Token)) != 1 {
		return "", false
	}
	return "/" + rest, true
}

func (r *Relay) routes() *http.ServeMux {
	mux := http.NewServeMux()
	for _, s := range []Signal{Logs, Metrics, Traces} {
		mux.HandleFunc("/v1/"+string(s), func(w http.ResponseWriter, req *http.Request) { r.export(w, req, s) })
	}
	mux.HandleFunc("/stats", func(w http.ResponseWriter, req *http.Request) {
		if !r.authorized(req) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(r.stats.Snapshot())
	})
	mux.HandleFunc("/history/nudge", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if !r.authorized(req) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.opts.HistoryNudge != nil {
			r.opts.HistoryNudge()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})
	mux.HandleFunc("/heartbeat", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if !r.authorized(req) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		reason := req.URL.Query().Get("reason")
		if reason == "" || len(reason) > 32 {
			reason = "request"
		}
		w.Header().Set("Content-Type", "application/json")
		if err := r.heartbeat(req.Context(), reason, ""); err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_, _ = w.Write([]byte("{}"))
	})
	return mux
}

func (r *Relay) authorized(req *http.Request) bool {
	got, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	return ok && r.opts.Token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(r.opts.Token)) == 1
}

func (r *Relay) export(w http.ResponseWriter, req *http.Request, s Signal) {
	if req.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !r.authorized(req) {
		r.stats.add("refused_unauthorized", 1)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.mu.Lock()
	refusing := r.refusing
	if !refusing {
		r.inflight++
		r.lastSeen = r.opts.Now()
	}
	r.mu.Unlock()
	if refusing {
		r.stats.add("refused_restarting", 1)
		w.Header().Set("Retry-After", "5")
		http.Error(w, "the relay is restarting; send this again", http.StatusServiceUnavailable)
		return
	}
	defer func() {
		r.mu.Lock()
		r.inflight--
		r.mu.Unlock()
	}()
	lane, lost := r.arrivalLane(req.Context())
	arrived := r.opts.Now()
	body, err := readBody(req)
	if err != nil {
		r.stats.add("refused_unreadable", 1)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	isJSON := strings.Contains(req.Header.Get("Content-Type"), "json")
	stale := false
	if r.fenced() && lost == "" {
		r.observeLane()
		stale = r.staleLane(lane.account, lane.gen)
	}
	cutoff, idx := lane.since, lane.idx
	if lost != "" {
		cutoff = time.Time{}
	}
	if stale {
		idx = nil
	}
	parts, droppedBefore, err := r.decode(s, body, isJSON, cutoff, idx)
	if err != nil {
		r.stats.add("refused_undecodable", 1)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if stale {
		for _, p := range parts {
			droppedBefore += p.records
		}
		parts = nil
	}
	if droppedBefore > 0 {
		r.stats.received(s, droppedBefore)
		r.stats.dropped(s, "before_lane", droppedBefore)
		if r.opts.Logf != nil {
			r.opts.Logf("drop before_lane: %d %s made before this sign-in's telemetry began at %s", droppedBefore, s, lane.since.Format(time.RFC3339Nano))
		}
	}
	if len(parts) == 0 {
		answer(w, isJSON)
		return
	}
	pid := r.senderPID(req)
	narrow := (r.projects() || r.opts.CatchAll != nil) && !r.takesUnplaced()
	for _, p := range parts {
		p.pid, p.narrow, p.account, p.lost, p.arrived = pid, narrow, lane.account, lost, arrived
		p.gen, p.idx = lane.gen, idx
		p.at = earliest(p.msg)
		p.startAt, p.endAt = intervalOf(p.msg)
		r.stats.received(s, p.records)
		if p.session != "" && !strings.HasPrefix(p.session, tracePrefix) {
			r.learnProcessIn(p.idx, pid, p.session)
			p.start = r.rules.conversationStart(p)
		}
	}
	for _, p := range parts {
		if p.session == "" {
			if pid == 0 && !r.takesUnplaced() {
				r.stats.dropped(s, "no_session_id", p.records)
				continue
			}
			p.session = procKey(pid)
		}
		r.route(p)
	}
	answer(w, isJSON)
}

func answer(w http.ResponseWriter, isJSON bool) {
	if isJSON {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

package relay

import (
	"context"
	"net/http"
	"net/netip"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
)

type Guide struct {
	ID      string
	Version int
	Source  string
	Since   time.Time
}

type Options struct {
	Correlators    []shape.Correlator
	Capturers      []shape.Capturer
	Token          string
	Hold           time.Duration
	TraceHold      time.Duration
	Lookup         func(sessionID string, now time.Time) (claim.Claim, bool)
	Guides         func(account, sessionID string) []Guide
	Resolve        func(c claim.Claim) (Policy, error)
	SignIn         SignIn
	CatchAll       func() (claim.Claim, bool)
	Router         Router
	NudgeRefresh   func(enrollment string)
	HeartbeatSend  func(ctx context.Context, beat *logspb.LogsData) error
	HeartbeatEvery time.Duration
	ClaimCacheTTL  time.Duration
	PolicyCacheTTL time.Duration
	PeerPID        func(client, server netip.AddrPort) (int, bool)
	ProcessAlive   func(pid int) bool
	HTTP           *http.Client
	HomeDir        string
	Dir            string
	Grace          time.Duration
	Now            func() time.Time
	Version        string
	Launch         string
	InstallMethod  string
	Installation   func() string
	HookLosses     func() map[string]int
	UpdateAuto     func() string
	Logf           func(format string, args ...any)
	Warnf          func(format string, args ...any)
	LaneFile       string
	TokenFile      string
	Profile        string

	HistoryBackfill func() *HistoryBackfillStats
	HistoryNudge    func()
}

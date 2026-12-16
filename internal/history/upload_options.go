package history

import (
	"context"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type Options struct {
	duringHoldings   func() error
	reviewAuthority  func(routing.State, routing.Project) bool
	ReviewAllowed    func() bool
	ReviewGeneration string
	ReviewSources    []agents.HistorySource
	ReviewUploads    bool
	ReviewRequest    string
	ReviewSince      string
	ReviewDiscovery  string
	StateDir         string
	Profile          string
	Account          string
	ServerKey        bool
	ServerKeyProject string
	ServerKeyAuthURL string
	AuthURL          string
	Version          string
	State            routing.State
	ReloadState      func() (routing.State, error)
	OnOrgAccessLost  func(orgID, authURL string, epochs map[string]int64, at time.Time)
	Sources          []agents.HistorySource
	SourcesChosen    bool
	Filter           *relay.ContentFilter
	Holdings         HoldingsChecker
	Transport        *Transport
	EndpointFor      func(projectID string) string
	ServerKeyFor     func(projectID string) (string, error)
	UserIDFor        func(project routing.Project, endpoint string) string
	ProjectLabel     func(project routing.Project) string
	Since            time.Time
	ActiveWindow     *time.Duration
	MaxReqBytes      int
	DryRun           bool
	RetryFailed      bool
	PlanFirst        bool
	FailOnSignInLost bool
	CheckSignInLost  func(ctx context.Context, account string) error
	Now              func() time.Time
	Progress         func(ProgressEvent)
	ConsentFor       func(global bool) hookrun.Consent
	Workers          int
	DiscoverWorkers  int
	Supervised       bool
	OfflineWait      time.Duration
	InfiniteOffline  bool
	InfiniteThrottle bool
	JobQueuedAt      time.Time
	JobGeneration    uint64
	FirstGeneration  uint64
	AcquireLock      func() (func(), error)
	OnStoreOpened    func(fenceAndClose func())
	BeforeDiscover   func([]agents.HistorySource) error
	OnFinish         func(ctx context.Context, status StatusStore, sum Summary, uploadErr error) error

	blockedLegacy map[string]error
	store         *Store
	worktrees     map[string]worktreeOrigin
}

type StatusStore interface {
	WriteBackfillStatus(ctx context.Context, st backfillmeta.Status) error
	ReadBackfillStatus(ctx context.Context) (backfillmeta.Status, bool, error)
}

func (opts Options) retryFailure(f FailedRecord) bool {
	return opts.RetryFailed && (opts.JobQueuedAt.IsZero() || f.FailedAt.Before(opts.JobQueuedAt))
}

func (opts *Options) settled(st *RouteState, key string) bool {
	failed, ok := st.IsFailed(key)
	return st.IsDone(key) || ok && !opts.retryFailure(failed)
}

func (opts Options) serialized() Options {
	var mu sync.Mutex
	if reload := opts.ReloadState; reload != nil {
		opts.ReloadState = func() (routing.State, error) {
			mu.Lock()
			defer mu.Unlock()
			return reload()
		}
	}
	if consent := opts.ConsentFor; consent != nil {
		opts.ConsentFor = func(global bool) hookrun.Consent {
			mu.Lock()
			defer mu.Unlock()
			return consent(global)
		}
	}
	if check := opts.CheckSignInLost; check != nil {
		opts.CheckSignInLost = func(ctx context.Context, account string) error {
			mu.Lock()
			defer mu.Unlock()
			return check(ctx, account)
		}
	}
	return opts
}

var progressKinds = map[ProgressKind]bool{
	ProgressDiscover:       true,
	ProgressSessionDone:    true,
	ProgressSessionFailed:  true,
	ProgressSessionSkipped: true,
	ProgressRouteBlocked:   true,
}

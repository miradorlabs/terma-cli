package agents

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
)

type HistoryFile struct {
	SourceSystem       string
	SessionID          string
	ParentSessionID    string
	OneWayParent       bool
	RequireParentRoute bool
	Path               string
	ExtraPaths         []string
	WatchDirs          []string
	SeenWatchFiles     []string
	ModTime            time.Time
	Active             bool
	OutsideSince       bool
	CompanionReadError string
	CacheToken         string
	RequiresCheckout   bool
}

type HistoryDiscoverOptions struct {
	ObserveOrigin func(cwd, remote string)
	Since         time.Time
	Now           time.Time
	ActiveWindow  time.Duration
}

type HistoryReadOptions struct {
	IncludeSupplemental bool
	ScanOnly            bool
	DisableScanCache    func()
	ObserveOrigin       func(cwd, remote string)
	AllowParent         func(parentSessionID string) bool
	ParentPresent       func(parentSessionID string) bool
	MaxRecordTime       time.Time
	AdmitPath           func(cwd, target string, isDir bool) bool
}

type HistoryResult struct {
	Scope, Event, InternalKey, WireKey string
	RequiresPrompts                    func(tool string) bool
	CallIDKey                          string
	PromptOnlyCalls                    map[string]bool
}

func (r *HistoryResult) AllowsWithoutPrompts(name string, success bool) bool {
	name = strings.TrimSpace(name)
	return success && name != "" && r.RequiresPrompts != nil && !r.RequiresPrompts(name)
}

type HistorySegment struct {
	Result             *HistoryResult
	SourceSystem       string
	SessionID          string
	Cwd                string
	FallbackRepoURL    string
	FallbackBranch     string
	UnverifiedRepo     bool
	RequiresCheckout   bool
	ExpectedOutsideGit bool
	NativeLogs         *logspb.LogsData
	NativeTraces       *tracepb.TracesData
	SupplementalLogs   *logspb.LogsData
	RecordCount        int
	StreamOffsets      map[string]int64
}

type WorktreeWitness = t3state.WorktreeWitness

func WorktreeRecoveryCandidate(ctx context.Context) func(HistoryFile) bool {
	candidate := t3state.RecoveryCandidate(ctx)
	return func(f HistoryFile) bool {
		return candidate(f.SourceSystem, f.SessionID)
	}
}

func (seg HistorySegment) IsWorktreePath() bool {
	return t3state.IsWorktreePath(seg.Cwd)
}

func (seg HistorySegment) CheckWorktreePath(ctx context.Context) (string, bool) {
	return t3state.CheckWorktreePath(ctx, seg.SourceSystem, seg.SessionID, seg.Cwd)
}

func (seg HistorySegment) WorktreeWorkspace(ctx context.Context, witnesses []WorktreeWitness) string {
	return t3state.WorktreeWorkspace(ctx, seg.SourceSystem, seg.SessionID, seg.Cwd, witnesses)
}

type HistorySource interface {
	Agent
	SourceSystem() string
	DiscoverHistory(ctx context.Context, opts HistoryDiscoverOptions) ([]HistoryFile, error)
	ReadHistory(ctx context.Context, file HistoryFile, opts HistoryReadOptions, emit func(HistorySegment) error) error
}

type HistorySessionSnapshot struct {
	ModTime time.Time
	Size    int64
	Token   string
	Busy    bool
}

type HistorySessionStatter interface {
	StatHistorySession(ctx context.Context, file HistoryFile, companions []HistoryFile) (HistorySessionSnapshot, error)
}

type HistoryScanUncacheable interface {
	ScanUncacheable() bool
}

type HistoryEnvReporter interface {
	HistoryEnvKeys() []string
}

func HistoryEnvKeys(list []Agent) []string {
	seen := map[string]bool{}
	var out []string
	for _, a := range list {
		r, ok := a.(HistoryEnvReporter)
		if !ok {
			continue
		}
		for _, k := range r.HistoryEnvKeys() {
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func HistoryNeedsCwd(src HistorySource) bool {
	if r, ok := src.(interface{ HistoryNeedsCwd() bool }); ok {
		return r.HistoryNeedsCwd()
	}
	if r, ok := src.(HistoryEnvReporter); ok {
		for _, k := range r.HistoryEnvKeys() {
			if v := os.Getenv(k); v != "" && !filepath.IsAbs(v) {
				return true
			}
		}
	}
	return false
}

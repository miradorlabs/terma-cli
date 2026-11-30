package agents

import (
	"context"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

type HistoryFile struct {
	SourceSystem       string
	SessionID          string
	ParentSessionID    string
	OneWayParent       bool
	Path               string
	ExtraPaths         []string
	WatchDirs          []string
	SeenWatchFiles     []string
	ModTime            time.Time
	Active             bool
	OutsideSince       bool
	CompanionReadError string
}

type HistoryDiscoverOptions struct {
	Since        time.Time
	Now          time.Time
	ActiveWindow time.Duration
}

type HistoryReadOptions struct {
	IncludeSupplemental bool
	RoutesWith          func(cwd, fallbackRepoURL, origin string, outsideGit bool) bool
	ParentPresent       func(parentSessionID string) bool
}

type HistorySegment struct {
	SourceSystem     string
	SessionID        string
	Cwd              string
	FallbackRepoURL  string
	FallbackBranch   string
	NativeLogs       *logspb.LogsData
	NativeTraces     *tracepb.TracesData
	SupplementalLogs *logspb.LogsData
	RecordCount      int
}

type HistorySource interface {
	Agent
	SourceSystem() string
	DiscoverHistory(ctx context.Context, opts HistoryDiscoverOptions) ([]HistoryFile, error)
	ReadHistory(ctx context.Context, file HistoryFile, opts HistoryReadOptions, emit func(HistorySegment) error) error
}

package harness

import (
	"context"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/serverkey"
)

type Signal string

const (
	SignalTraces  Signal = "traces"
	SignalLogs    Signal = "logs"
	SignalMetrics Signal = "metrics"
)

var AllSignals = []Signal{SignalTraces, SignalLogs, SignalMetrics}

type Exporter struct {
	Endpoint           string
	APIKey             string
	Signals            []Signal
	ResourceAttributes map[string]string
	ProjectID          string

	HelperPath string
}

func (e Exporter) HasSignal(s Signal) bool {
	return slices.Contains(e.Signals, s)
}

func (e Exporter) SignalEndpoint(s Signal) string {
	if e.Endpoint == "" {
		return ""
	}
	return strings.TrimRight(e.Endpoint, "/") + "/v1/" + string(s)
}

func (e Exporter) ResourceAttributesValue() string {
	keys := make([]string, 0, len(e.ResourceAttributes))
	for k, v := range e.ResourceAttributes {
		if k == "" || v == "" {
			continue
		}
		if strings.ContainsAny(k, ",=") || strings.ContainsAny(v, ",=") {
			continue
		}
		keys = append(keys, k)
	}
	slices.Sort(keys)

	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+e.ResourceAttributes[k])
	}
	return strings.Join(pairs, ",")
}

type Detection struct {
	Found   bool
	Version string
	Path    string
}

type Conflict struct {
	Key        string
	Value      string
	Reason     string
	Credential bool

	Scope     string
	Clearable bool

	Advisory bool
}

const (
	ScopeUserSettings = "user settings"
	ScopeEnvironment  = "shell environment"
	ScopeProject      = "project settings"
	ScopeManaged      = "managed settings"
	ScopeProfile      = "profile settings"
)

type DisconnectResult struct {
	Removed     int
	Restored    int
	Skipped     []string
	Unjournaled bool
}

type Status struct {
	HasPolicy    bool
	ConfigPath   string
	Exists       bool
	Connected    bool
	Endpoint     string
	Signals      []Signal
	StaleContent bool

	ManagedKeys int

	Conflicts []Conflict

	KeyPrefix string
	ProjectID string
}

type Harness interface {
	Name() string
	DisplayName() string

	Detect(ctx context.Context) Detection

	ConfigPath() (string, error)

	Status() (Status, error)

	ConflictsWith(e Exporter) ([]Conflict, error)

	Connect(e Exporter, clearConflicts bool) error

	Disconnect() (DisconnectResult, error)

	Local(root string) (Harness, bool)
	CurrentCredential(endpoint, projectID string) (key string, ok bool)
	Backup(endpoint string) (path string, err error)
}

func SignalNames(signals []Signal) []string {
	out := make([]string, 0, len(signals))
	for _, s := range signals {
		out = append(out, string(s))
	}
	return out
}

func SignalsFromNames(names []string) []Signal {
	var out []Signal
	for _, s := range AllSignals {
		for _, n := range names {
			if Signal(strings.ToLower(strings.TrimSpace(n))) == s {
				out = append(out, s)
				break
			}
		}
	}
	return out
}

func WithoutSignal(signals []Signal, drop Signal) []Signal {
	out := signals[:0]
	for _, s := range signals {
		if s != drop {
			out = append(out, s)
		}
	}
	return out
}

func MaskKey(key string) string {
	if key == "" {
		return ""
	}
	return serverkey.Mask(key)
}

type LocalOffOnly interface {
	LocalOffOnly()
}

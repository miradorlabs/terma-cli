package doctor

import "time"

type Status int

const (
	Pass Status = iota
	Warn
	Fail
	Skip
)

func (s Status) String() string {
	switch s {
	case Pass:
		return "ok"
	case Warn:
		return "warn"
	case Fail:
		return "FAIL"
	default:
		return "skip"
	}
}

type Check struct {
	Key          string
	Name         string
	Status       Status
	Detail       string
	Fix          string
	Inconclusive bool
	Ready, Of    int
	Duration     time.Duration
}

type Report struct {
	Checks []Check
}

func (r Report) Failed() bool {
	for _, c := range r.Checks {
		if c.Status == Fail {
			return true
		}
	}
	return false
}

const (
	KeyBinary        = "binary"
	KeyAuth          = "auth"
	KeyProject       = "project"
	KeyHooks         = "hooks"
	KeyUserHooks     = "user-hooks"
	KeyAgentHooks    = "agent-hooks"
	KeyHarness       = "harness"
	KeyCompatibility = "compatibility"
	KeyRouting       = "routing"
	KeyStatusLine    = "statusline"
	KeySpool         = "spool"
	KeyOutbox        = "outbox"
	KeyHistory       = "history"
	KeyStateFormat   = "state-format"
	KeyBackend       = "backend"
	KeyGitHubApp     = "github-app"
)

func Build(checks []Check) Report { return Report{Checks: checks} }

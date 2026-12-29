package doctor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

type Env struct {
	ConfigDir, StateDir string
	Agents              *agents.Registry
	Config              *config.Config
	ConfigErr           error
	Exe, HookExecutable string
	BinDirs             []string
	Root, GitDir        string
	RepoErr             error
	Probes              Probes
	Updates             []Row
	Routing             *Routing
}

type Probes struct {
	Spool      func() SpoolState
	Deliver    func(ctx context.Context) (Delivery, error)
	Endpoint   func(projectID string) string
	Relay      func() Relay
	Credential func() (Credential, error)
	Keys       Keys
	SignInFix  string
	StateReady func() (bool, []string)
}

func (p Probes) signInFix() string { return cmp.Or(p.SignInFix, "terma setup") }

type Credential struct {
	Email, OrganizationID string
	OtherEnvironment      bool
	InFile                bool
	Locked                bool
	SignInAfterUpdate     bool
	ServerKey             string
	ViaDesktop            bool
	Retired               bool
	Interrupted           bool
}

const RetiredFix = "terma update && terma login"

func (c Credential) Origin() string {
	if c.ViaDesktop && c.ServerKey == "" {
		return ", signed in through Terma Desktop"
	}
	return ""
}

func (c Credential) Storage() string {
	if c.InFile {
		return "in plain text"
	}
	return "in the system keychain"
}

type Keys func(agent, projectID string) string

func (k Keys) has(agent, projectID string) bool {
	return k != nil && (agent != "" && k(agent, projectID) != "" || k("", projectID) != "")
}

type Relay struct {
	Addr                             string
	Running, Squatted                bool
	LastFailure                      string
	Environment                      string
	HookStarted                      bool
	Version                          string
	Earlier                          bool
	ServiceInstalled, ServiceCurrent bool
	OutboxLosses                     map[string]int
	OutboxLossAt                     time.Time
	Token                            string
}

type SpoolState struct {
	Open        bool
	Queued      int
	WriteErr    error
	NextAttempt time.Time
	Windows     map[string]time.Time
}

type Delivery struct {
	Sent        int
	Err         error
	Failures    []Failure
	Endpoints   []string
	Delivered   string
	Undelivered []string

	SignInUnavailable bool
}

type Failure struct {
	ProjectID, Endpoint                                       string
	Err                                                       error
	Refused, KeyRefused, SignInRefused, TokenRefused, Retired bool
}

type Progress struct {
	Start func(name string)
	Done  func(c Check)
}

func (p Progress) starting(name string) {
	if p.Start != nil {
		p.Start(name)
	}
}

func (p Progress) finished(c Check) {
	if p.Done != nil {
		p.Done(c)
	}
}

func Run(ctx context.Context, env Env, progress Progress) Report {
	var checks []Check
	add := func(c Check) {
		checks = append(checks, c)
		progress.finished(c)
	}
	timed := func(key, name string, fn func() Check) {
		progress.starting(name)
		start := time.Now()
		c := fn()
		c.Key, c.Name, c.Duration = key, name, time.Since(start)
		add(c)
	}

	timed(KeyBinary, "terma on PATH", func() Check {
		return BinaryCheck(env.Exe, env.HookExecutable, env.BinDirs)
	})

	if env.ConfigErr != nil {
		add(Check{Key: KeyAuth, Name: "configuration", Status: Fail, Detail: env.ConfigErr.Error()})
		return Build(checks)
	}
	cfg := env.Config
	d := &run{ctx: ctx, env: env, cfg: cfg}
	timed(KeyAuth, "signed in", d.signedIn)
	if env.Probes.StateReady != nil {
		if ready, old := env.Probes.StateReady(); !ready {
			timed(KeyStateFormat, "set up for this version", func() Check { return StateFormatCheck(old) })
			return Build(checks)
		}
	}

	d.nonGit = env.RepoErr == nil && env.GitDir == ""
	d.collectionChecks(timed)

	timed(KeyHooks, "commit hooks in effect", d.commitHooks)

	if c, ok := UserHooksCheck(env.Agents, cfg.Harnesses); ok {
		timed(KeyUserHooks, "machine-wide hooks run", func() Check { return c })
	}
	timeAgentHooks(ctx, env, cfg.Harnesses, timed)

	timed(KeyHarness, "agent exporting to Terma", func() Check { return unlessCaptureOff(d.pol, d.agentsExporting()) })
	if r := relayFacts(env.Probes); r.lostRecently() {
		timed(KeyOutbox, "records lost", func() Check { return OutboxCheck(r) })
	}

	for _, a := range checkedStatusLines(ctx, env.Agents, cfg.Harnesses) {
		timed(KeyStatusLine, a.DisplayName()+" status line", func() Check { return d.statusLine(a) })
	}

	timed(KeySpool, "event spool", d.eventSpool)
	timed(KeyBackend, "backend receives events", func() Check {
		return BackendCheck(ctx, env.Probes, d.projectID)
	})

	return Build(checks)
}

type run struct {
	ctx       context.Context
	env       Env
	cfg       *config.Config
	pol       config.Policy
	nonGit    bool
	admitted  bool
	projectID string
	project   *routing.Project
}

func unlessCaptureOff(pol config.Policy, c Check) Check {
	if c.Status != Pass || !pol.Expired(time.Now()) {
		return c
	}
	detail := "capture is off: " + captureOff
	if c.Detail != "" {
		detail = c.Detail + ", but " + detail
	}
	return Check{Status: Warn, Detail: detail, Fix: "terma setup"}
}

func (d *run) signedIn() Check {
	cfg := d.cfg
	if cfg.APIKey != "" {
		return Check{Status: Pass, Detail: "using TERMA_API_KEY"}
	}
	var cred Credential
	err := errors.New("no credential probe")
	if d.env.Probes.Credential != nil {
		cred, err = d.env.Probes.Credential()
	}
	if err == nil && cred.SignInAfterUpdate {
		return Check{Status: Fail, Detail: "terma was updated and now signs in once per person: the sign-ins it kept before are retired",
			Fix: "terma setup"}
	}
	if err == nil && cred.Locked {
		return Check{Status: Fail, Detail: "the system keychain holding your credentials is locked or unavailable",
			Fix: "unlock it: log in to your desktop session, or over SSH on macOS run `security unlock-keychain`"}
	}
	if err != nil && cfg.ServerKeySignIn {
		return Check{Status: Fail, Detail: "set up with a server key, but this machine holds none for the project", Fix: "TERMA_API_KEY=<the project's server key> terma setup"}
	}
	if err != nil {
		if damaged, ok := errors.AsType[*config.DamagedFileError](err); ok {
			return Check{Status: Fail, Detail: damaged.Error(), Fix: damagedFix(damaged)}
		}
		return Check{Status: Fail, Detail: "no credential for this environment", Fix: "terma setup"}
	}
	if cred.OtherEnvironment && cfg.ServerKeySignIn {
		return Check{Status: Fail, Detail: "the server key was set up against a different auth host", Fix: "TERMA_API_KEY=<the project's server key> terma setup"}
	}
	if cred.OtherEnvironment {
		return Check{Status: Fail, Detail: "signed in against a different environment", Fix: "terma setup"}
	}
	if cred.Retired {
		return Check{Status: Fail, Detail: "Terma no longer accepts this sign-in: update terma and run `terma login`; until then nothing is sent, and what is queued waits",
			Fix: RetiredFix}
	}
	if cred.Interrupted {
		return Check{Status: Fail, Detail: "the sign-in's last refresh was interrupted, so what is collected waits on this machine", Fix: "terma setup"}
	}
	who, storage := cmp.Or(cred.Email, "your account"), cred.Origin()+", credentials "+cred.Storage()
	if cred.ServerKey != "" {
		who, storage = "server key "+cred.ServerKey, ""
	}
	env := ""
	if cfg.Environment != config.EnvProd {
		env = " [" + cfg.Environment + "]"
	}
	detail := who + " in " + cmp.Or(cfg.OrganizationName, cred.OrganizationID) + env + storage
	if cfg.ProfileEnvironment != "" && cfg.ProfileEnvironment != cfg.Environment {
		return Check{Status: Warn, Detail: detail + ", but the profile records " + cfg.ProfileEnvironment +
			", so hooks, which run without TERMA_ENV, hold this environment's events",
			Fix: "TERMA_ENV=" + cfg.Environment + " terma setup"}
	}
	return Check{Status: Pass, Detail: detail}
}

func damagedFix(e *config.DamagedFileError) string {
	return "move " + output.TildePath(e.Path) + " aside, then run `terma setup`"
}

func (d *run) commitHooks() Check {
	if d.nonGit {
		return Check{Status: Skip, Detail: "not a Git repository"}
	}
	if d.env.RepoErr != nil {
		return Check{Status: Skip, Detail: "not inside a repository"}
	}
	now := time.Now()
	verdict := d.judgeCommitHooks(now)
	c := CommitHooksCheck(verdict)
	if verdict == CommitHooksOff && GitHooksOff(d.pol, now) {
		c.Fix = GitHooksOffStep
	}
	return c
}

func (d *run) agentsExporting() Check {
	if claim.Enabled(d.env.StateDir) {
		return RelayCheck(d.env.Agents, d.env.Probes.Relay(), d.env.Probes.Keys, d.projectID, d.cfg.Environment, d.cfg.Harnesses, d.env.Probes.signInFix())
	}
	verdicts := JudgeHarnesses(d.ctx, d.env.Agents, d.cfg.OTLPURL, d.projectID, d.env.Root)
	return HarnessCheck(d.env.Agents, verdicts, d.cfg.OTLPURL, d.projectID, d.admitted)
}

func (d *run) eventSpool() Check {
	s := d.env.Probes.Spool()
	if !s.Open {
		return Check{Status: Fail, Detail: "cannot open the spool directory"}
	}
	n := s.Queued
	if s.WriteErr != nil {
		return Check{Status: Fail, Detail: "events cannot be written to the spool: " + s.WriteErr.Error(), Fix: "check permissions and free space on " + output.TildePath(d.env.StateDir)}
	}
	if d.projectID != "" && !d.env.Probes.Keys.has("", d.projectID) {
		return Check{Status: Fail, Detail: fmt.Sprintf("%d queued; nothing on this machine may send them to %s: no sign-in, nor a project key", n, cmp.Or(d.cfg.ProjectName, d.projectID)), Fix: d.env.Probes.signInFix()}
	}
	return Check{Status: Pass, Detail: fmt.Sprintf("%d queued, spool writable", n)}
}

func BackendCheck(ctx context.Context, p Probes, projectID string) Check {
	if projectID != "" && !p.Keys.has("", projectID) {
		return Check{Status: Skip, Inconclusive: true, Detail: "no sign-in or project key on this machine; nothing can be delivered", Fix: p.signInFix()}
	}
	res, err := p.Deliver(ctx)
	if err != nil {
		return Check{Status: Fail, Detail: err.Error(), Fix: "terma setup"}
	}
	var others []string
	var othersFix string
	if res.Err != nil {
		if i := slices.IndexFunc(res.Failures, func(f Failure) bool { return f.ProjectID == projectID }); i >= 0 {
			f := res.Failures[i]
			return Check{Status: Fail, Detail: "this project's events were not delivered: " + describeFailure(f), Fix: failureFix(f)}
		}
		if res.SignInUnavailable {
			detail := "nothing was sent"
			if res.Sent > 0 {
				detail = "delivered " + res.Delivered
			}
			if p.Spool != nil {
				detail += fmt.Sprintf(", %d still queued", p.Spool().Queued)
			}
			return Check{Status: Fail, Detail: detail + ": " + res.Err.Error(), Fix: p.signInFix()}
		}
		if len(res.Failures) == 0 {
			return Check{Status: Fail, Detail: "flush failed: " + res.Err.Error(), Fix: "check the network, then run `terma doctor` again (it retries delivery)"}
		}
		for _, f := range res.Failures {
			others = append(others, "another project's events were not delivered: "+f.ProjectID+" "+describeFailure(f))
		}
		othersFix = failureFix(res.Failures[0])
	}
	delivered, undelivered := res.Delivered, res.Undelivered
	hosts := res.Endpoints
	if len(hosts) == 0 && p.Endpoint != nil {
		if endpoint := p.Endpoint(projectID); endpoint != "" {
			hosts = []string{endpoint}
		}
	}
	empty := res.Sent == 0 && len(undelivered) == 0
	flushDetail := "flushed " + cmp.Or(delivered, "0 events")
	if len(hosts) > 0 {
		flushDetail += " to " + strings.Join(hosts, ", ")
	}
	if empty {
		flushDetail = "nothing queued to send"
		if len(others) == 0 && len(hosts) > 0 {
			flushDetail = "nothing queued; delivers to " + strings.Join(hosts, ", ")
		}
	}
	detail := strings.Join(append(append([]string{flushDetail}, undelivered...), others...), "; ")
	if len(others) > 0 {
		return Check{Status: Warn, Detail: detail, Fix: othersFix}
	}
	if empty {
		return Check{Status: Skip, Detail: detail}
	}
	if res.Sent == 0 {
		return Check{Status: Skip, Inconclusive: true, Detail: detail}
	}
	return Check{Status: Pass, Detail: detail}
}

func describeFailure(f Failure) string {
	if f.Refused {
		return "refused by " + f.Endpoint + " (" + f.Err.Error() + ")"
	}
	return "not sent to " + f.Endpoint + " (" + f.Err.Error() + ")"
}

func failureFix(f Failure) string {
	if f.Retired {
		return RetiredFix
	}
	if f.KeyRefused {
		return "the key this machine holds for project " + f.ProjectID + " was refused by " + f.Endpoint + " — it may have been revoked, or belong to another environment"
	}
	if f.SignInRefused {
		return "your sign-in was refused for project " + f.ProjectID + " by " + f.Endpoint + " — check you still belong to its organization, or run `terma setup` again"
	}
	if f.TokenRefused {
		return "your sign-in's token was refused by " + f.Endpoint + " — run `terma doctor` again, or `terma login` to sign in again"
	}
	return "check the network and " + f.Endpoint + ", then run `terma doctor` again (it retries delivery)"
}

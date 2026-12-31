package doctor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func listed(t *testing.T) (root, gitDir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root = filepath.Join(t.TempDir(), "one")
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", root, "remote", "add", "origin", "git@github.com:acme/one.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v\n%s", err, out)
	}
	return root, filepath.Join(root, ".git")
}

func env(t *testing.T, p Probes) Env {
	root, gitDir := listed(t)
	if p.Deliver == nil {
		p.Deliver = func(context.Context) (Delivery, error) { return Delivery{}, nil }
	}
	p.Endpoint = func(string) string { return "https://otlp.example" }
	cfg := &config.Config{Environment: config.EnvProd, ProjectID: "p1", ProjectName: "One",
		Policy: fetched(config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/one"}})}
	return Env{ConfigDir: t.TempDir(), StateDir: t.TempDir(), Agents: agents.New(agentstest.Agent{ID: "fake"}), Config: cfg, Root: root, GitDir: gitDir, Probes: p}
}

func fetched(p config.Policy) config.Policy {
	p.ProjectID, p.FetchedAt = "p1", time.Now()
	return p
}

func signedIn() (Credential, error) {
	return Credential{Email: "dev@example.com", OrganizationID: "org_a"}, nil
}

func check(r Report, key string) Check {
	for _, c := range r.Checks {
		if c.Key == key {
			return c
		}
	}
	return Check{Key: "missing"}
}

func TestDoctorJudgesTheSignInFromItsProbe(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cred   func() (Credential, error)
		status Status
	}{
		"signed in":         {signedIn, Pass},
		"not signed in":     {func() (Credential, error) { return Credential{}, errors.New("no credential") }, Fail},
		"other environment": {func() (Credential, error) { return Credential{OtherEnvironment: true}, nil }, Fail},
		"no probe":          {nil, Fail},
	} {
		t.Run(name, func(t *testing.T) {
			c := check(Run(t.Context(), env(t, Probes{Credential: tc.cred, Spool: func() SpoolState { return SpoolState{} }}), Progress{}), KeyAuth)
			if c.Status != tc.status || tc.status == Fail && c.Fix != "terma setup" {
				t.Fatalf("signed in = %+v", c)
			}
		})
	}
}

func TestDoctorSaysAnUpdateNeedsASignIn(t *testing.T) {
	t.Parallel()
	updated := func() (Credential, error) { return Credential{SignInAfterUpdate: true}, nil }
	c := check(Run(t.Context(), env(t, Probes{Credential: updated, Spool: func() SpoolState { return SpoolState{} }}), Progress{}), KeyAuth)
	if c.Status != Fail || !strings.Contains(c.Detail, "updated") || c.Fix != "terma setup" {
		t.Fatalf("signed in = %+v", c)
	}
}

func TestNothingToSendNamesTheSignInsFix(t *testing.T) {
	t.Parallel()
	p := Probes{Keys: func(string, string) string { return "" }, SignInFix: RetiredFix}
	if c := BackendCheck(t.Context(), p, "p1"); c.Status != Skip || !c.Inconclusive || c.Fix != RetiredFix {
		t.Fatalf("backend check = %+v, want inconclusive skip with fix %q", c, RetiredFix)
	}
}

func TestDoctorTellsALockedKeychainFromNoSignIn(t *testing.T) {
	t.Parallel()
	locked := func() (Credential, error) { return Credential{Locked: true}, nil }
	c := check(Run(t.Context(), env(t, Probes{Credential: locked, Spool: func() SpoolState { return SpoolState{} }}), Progress{}), KeyAuth)
	if c.Status != Fail || !strings.Contains(c.Detail, "keychain") || !strings.Contains(c.Fix, "unlock") {
		t.Fatalf("locked keychain = %+v", c)
	}
	for cred, want := range map[Credential]string{
		{Email: "dev@example.com", OrganizationID: "org_a"}:                   "credentials in the system keychain",
		{Email: "dev@example.com", OrganizationID: "org_a", InFile: true}:     "credentials in plain text",
		{Email: "dev@example.com", OrganizationID: "org_a", ViaDesktop: true}: "dev@example.com, signed in through Terma Desktop, credentials in the system keychain",
	} {
		probe := func() (Credential, error) { return cred, nil }
		if c := check(Run(t.Context(), env(t, Probes{Credential: probe, Spool: func() SpoolState { return SpoolState{} }}), Progress{}), KeyAuth); c.Status != Pass || !strings.Contains(c.Detail, want) {
			t.Fatalf("signed in = %+v, want %q", c, want)
		}
	}
}

func TestDoctorAndStatusOnAServerKey(t *testing.T) {
	t.Parallel()
	keyed := func() (Credential, error) {
		return Credential{ServerKey: "ter_srv_0123…", OrganizationID: "org_a"}, nil
	}
	none := func() (Credential, error) { return Credential{}, errors.New("no server key") }
	run := func(probe func() (Credential, error)) Env {
		e := env(t, Probes{Credential: probe, Spool: func() SpoolState { return SpoolState{} }})
		e.Config.ServerKeySignIn = true
		return e
	}
	if c := check(Run(t.Context(), run(keyed), Progress{}), KeyAuth); c.Status != Pass || c.Detail != "server key ter_srv_0123… in org_a" {
		t.Fatalf("signed in = %+v", c)
	}
	if c := check(Run(t.Context(), run(none), Progress{}), KeyAuth); c.Status != Fail || !strings.Contains(c.Fix, "TERMA_API_KEY") {
		t.Fatalf("no key = %+v", c)
	}
	signedIn, err := Local(t.Context(), run(keyed))
	if err != nil {
		t.Fatal(err)
	}
	signedOut, err := Local(t.Context(), run(none))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(signedIn.Rows, Row{"Account", "server key ter_srv_0123… in org_a"}) || len(signedIn.Checks) != len(signedOut.Checks)-1 {
		t.Fatalf("status rows %v, checks %+v", signedIn.Rows, signedIn.Checks)
	}
	if !slices.Contains(signedOut.Rows, Row{"Account", "not signed in — run `TERMA_API_KEY=<the project's server key> terma setup`"}) {
		t.Fatalf("status rows without the key %v", signedOut.Rows)
	}
}

func TestDoctorWarnsWhenTheProfileRecordsAnotherEnvironment(t *testing.T) {
	t.Parallel()
	e := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{} }})
	e.Config = &config.Config{Environment: config.EnvDev, ProfileEnvironment: config.EnvProd}
	c := check(Run(t.Context(), e, Progress{}), KeyAuth)
	if c.Status != Warn || c.Fix != "TERMA_ENV=dev terma setup" || !strings.Contains(c.Detail, "records prod") {
		t.Fatalf("signed in = %+v", c)
	}
	e.Config = &config.Config{Environment: config.EnvDev, ProfileEnvironment: config.EnvDev}
	if c := check(Run(t.Context(), e, Progress{}), KeyAuth); c.Status != Pass {
		t.Fatalf("pinned profile = %+v", c)
	}
}

func TestDoctorJudgesTheSpoolFromItsProbes(t *testing.T) {
	t.Parallel()
	keyed := Keys(func(agent, project string) string {
		if agent == "" && project == "p1" {
			return "ter_srv_…"
		}
		return ""
	})
	for name, tc := range map[string]struct {
		spool  SpoolState
		keys   Keys
		status Status
		detail string
	}{
		"unwritable": {SpoolState{Open: true, WriteErr: errors.New("read-only file system")}, keyed, Fail, "cannot be written"},
		"keyless":    {SpoolState{Open: true, Queued: 3}, nil, Fail, "no sign-in, nor a server key"},
		"closed":     {SpoolState{}, keyed, Fail, "cannot open"},
		"healthy":    {SpoolState{Open: true, Queued: 3}, keyed, Pass, "3 queued"},
	} {
		t.Run(name, func(t *testing.T) {
			p := Probes{Credential: signedIn, Keys: tc.keys, Spool: func() SpoolState { return tc.spool }}
			c := check(Run(t.Context(), env(t, p), Progress{}), KeySpool)
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) {
				t.Fatalf("event spool = %+v", c)
			}
		})
	}
}

func TestTheBackendCheckTellsThisProjectFromAnother(t *testing.T) {
	t.Parallel()
	keys := Keys(func(string, string) string { return "ter_srv_…" })
	deliver := func(project string) func(context.Context) (Delivery, error) {
		return func(context.Context) (Delivery, error) {
			return Delivery{Err: errors.New("refused"), Failures: []Failure{{ProjectID: project, Err: errors.New("401"), Refused: true, KeyRefused: true}}}, nil
		}
	}
	if c := BackendCheck(t.Context(), Probes{Keys: keys, Deliver: deliver("p1")}, "p1"); c.Status != Fail {
		t.Fatalf("this project's refusal = %+v", c)
	}
	other := BackendCheck(t.Context(), Probes{Keys: keys, Deliver: deliver("p2"), Endpoint: func(string) string { return "https://otlp.example" }}, "p1")
	if other.Status == Fail {
		t.Fatalf("another project's refusal failed this one: %+v", other)
	}
}

func TestStatusSaysWhatDoctorWould(t *testing.T) {
	t.Parallel()
	e := env(t, Probes{Credential: func() (Credential, error) { return Credential{}, errors.New("none") },
		Spool: func() SpoolState { return SpoolState{Open: true, Queued: 2} }})
	rep, err := Local(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{}
	for _, r := range rep.Rows {
		rows[r.Label] = r.Value
	}
	if !strings.Contains(rows["Account"], "not signed in") || !strings.Contains(rows["Repository"], "github.com/acme/one is in your policy's repositories") ||
		!strings.Contains(rows["Spool"], "2 event(s) queued, no sign-in or server key") {
		t.Fatalf("rows = %v", rows)
	}
	fixes := map[string]bool{}
	for _, c := range rep.Checks {
		fixes[c.Fix] = true
	}
	if !fixes["terma setup"] || !fixes["terma doctor"] {
		t.Fatalf("checks = %+v", rep.Checks)
	}
}

func TestDoctorChecksTheRepositoryList(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		pol  config.Policy
		want Status
		text string
	}{
		"listed":   {fetched(config.Policy{Mode: config.ModeRepo, Repositories: []string{"GitHub.com/Acme/One"}}), Pass, "github.com/acme/one is in your policy's repositories"},
		"unlisted": {fetched(config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/two"}}), Warn, "add github.com/acme/one to your collection policy in the Terma web app"},
		"global":   {fetched(config.Policy{Mode: config.ModeGlobal, DefaultProjectID: "p9"}), Pass, "the project recorded at setup (p9)"},
	} {
		t.Run(name, func(t *testing.T) {
			e := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{Open: true} }})
			e.Config.ProjectID, e.Config.ProjectName = "", ""
			e.Config.Policy = tc.pol
			c := check(Run(t.Context(), e, Progress{}), KeyProject)
			if c.Status != tc.want || !strings.Contains(c.Detail+c.Fix, tc.text) {
				t.Fatalf("repository = %+v, want %s with %q", c, tc.want, tc.text)
			}
		})
	}
}

func TestProjectLabel(t *testing.T) {
	t.Parallel()
	const id, other = "aaaaaaaa-0000-4000-8000-000000000001", "aaaaaaaa-0000-4000-8000-000000000002"
	for _, c := range []struct {
		name string
		cfg  config.Config
		want string
	}{
		{"named", config.Config{Project: id, ProjectName: "Acme Web", OrganizationName: "Acme", Environment: config.EnvProd}, `project "Acme Web" (aaaaaaaa) in Acme`},
		{"off production", config.Config{Project: id, ProjectName: "Acme Web", OrganizationID: "org-1", Environment: "dev"}, `project "Acme Web" (aaaaaaaa) in org-1 (dev)`},
		{"the name is another project's", config.Config{Project: other, ProjectName: "Acme API", OrganizationName: "Acme"}, "project " + id + " in Acme"},
		{"a person's own sign-in", config.Config{Project: id, ProjectName: config.PersonalProjectName, OrganizationName: "Acme"}, UserProfile},
		{"a person's own sign-in, under --project", config.Config{Project: id, ProjectID: other, ProjectName: config.PersonalProjectName, OrganizationName: "Acme"}, UserProfile},
		{"a server key's project named Personal", config.Config{Project: id, ProjectName: "Personal", OrganizationName: "Acme", ServerKeySignIn: true}, `project "Personal" (aaaaaaaa) in Acme`},
		{"no project", config.Config{}, "this machine"},
	} {
		if c.name != "no project" {
			c.cfg.Policy = config.Policy{ProjectID: id}
		}
		if got := ProjectLabel(&c.cfg); got != c.want {
			t.Errorf("%s: ProjectLabel = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRepositoryCheckSaysWhyNothingIsListed(t *testing.T) {
	t.Parallel()
	pol := fetched(config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/one"}})
	if c := RepositoryCheck(pol, "", "", nil); c.Status != Warn || !strings.Contains(c.Detail, "not a git repository") {
		t.Fatalf("outside git = %+v", c)
	}
	_, gitDir := listed(t)
	for _, args := range [][]string{{"set-url", "origin", "/srv/git/one.git"}, {"remove", "origin"}} {
		if out, err := exec.Command("git", append([]string{"-C", filepath.Dir(gitDir), "remote"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git remote %v: %v\n%s", args, err, out)
		}
		if c := RepositoryCheck(pol, "", gitDir, nil); c.Status != Warn || !strings.Contains(c.Detail, "no origin") {
			t.Fatalf("after git remote %v: %+v", args, c)
		}
	}
}

func TestRepositoryCheckAdvisesOnAnSSHAlias(t *testing.T) {
	t.Parallel()
	_, gitDir := listed(t)
	pol := fetched(config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/one"}})
	for origin, alias := range map[string]bool{
		"git@github-work:acme/one.git":          true,
		"ssh://git@github-work:22/acme/one":     true,
		"git@github.com:acme/two.git":           false,
		"ssh://git@localhost:2222/acme/one.git": false,
	} {
		if out, err := exec.Command("git", "-C", filepath.Dir(gitDir), "remote", "set-url", "origin", origin).CombinedOutput(); err != nil {
			t.Fatalf("git remote set-url: %v\n%s", err, out)
		}
		c := RepositoryCheck(pol, "", gitDir, nil)
		advised := strings.Contains(c.Fix, "git remote set-url origin 'git@<real host>:acme/one.git'") && strings.Contains(c.Fix, "core.sshCommand")
		if c.Status != Warn || advised != alias || alias && strings.Contains(c.Fix, "ask a project admin") {
			t.Errorf("%s: %+v", origin, c)
		}
	}
}

func TestLocalReportChecksTheRepositoryList(t *testing.T) {
	t.Parallel()
	for mode, wantAsk := range map[string]bool{config.ModeGlobal: false, config.ModeRepo: true} {
		t.Run(mode, func(t *testing.T) {
			e := env(t, Probes{Credential: signedIn})
			e.Config.Policy = fetched(config.Policy{Mode: mode, Repositories: []string{"github.com/acme/two"}})
			rep, err := Local(t.Context(), e)
			if err != nil {
				t.Fatal(err)
			}
			asks := false
			for _, c := range rep.Checks {
				asks = asks || strings.Contains(c.Fix, "to your collection policy in the Terma web app")
			}
			if asks != wantAsk {
				t.Fatalf("%s mode: asks for the list = %v, rows %v", mode, asks, rep.Rows)
			}
		})
	}
}

func TestGlobalDestinationNamesOnlyTheResolvedProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cfg  config.Config
		want string
	}{
		{config.Config{ProjectID: "p9", ProjectName: "Engineering", Policy: config.Policy{DefaultProjectID: "p9"}}, "report to Engineering"},
		{config.Config{ProjectID: "p1", ProjectName: "Other", Policy: config.Policy{DefaultProjectID: "p9"}}, "setup (p9)"},
		{config.Config{}, "the project recorded at setup"},
	} {
		if got := GlobalDestination(&tc.cfg); !strings.HasSuffix(got, tc.want) {
			t.Errorf("GlobalDestination(%+v) = %q, want suffix %q", tc.cfg, got, tc.want)
		}
	}
}

func TestTheBackendCheckPassesOnAnAcceptedFlush(t *testing.T) {
	t.Parallel()
	keys := Keys(func(string, string) string { return "ter_srv_…" })
	probes := func(d Delivery) Probes {
		return Probes{Keys: keys, Endpoint: func(string) string { return "https://otlp.example" },
			Deliver: func(context.Context) (Delivery, error) { return d, nil }}
	}
	if c := BackendCheck(t.Context(), probes(Delivery{Sent: 1, Delivered: "1 event"}), "p1"); c.Status != Pass || c.Inconclusive {
		t.Fatalf("accepted flush = %+v", c)
	}
	if c := BackendCheck(t.Context(), probes(Delivery{}), "p1"); c.Status != Skip || c.Inconclusive || c.Detail != "nothing queued; delivers to https://otlp.example" {
		t.Fatalf("empty queue = %+v", c)
	}
	if c := BackendCheck(t.Context(), probes(Delivery{Delivered: "0 events", Undelivered: []string{"holding 2 for a sign-in"}}), "p1"); c.Status != Skip || !c.Inconclusive || !strings.Contains(c.Detail, "holding 2") {
		t.Fatalf("undelivered queue = %+v", c)
	}
}

func TestDoctorEmptySpoolReportsSetupReady(t *testing.T) {
	r := healthy()
	r.Environment = config.EnvProd
	e := env(t, Probes{
		Credential: signedIn,
		Keys:       keyed,
		Relay:      func() Relay { return r },
		Spool:      func() SpoolState { return SpoolState{Open: true} },
	})
	t.Setenv("PATH", t.TempDir())
	token := claim.TokenPath(e.StateDir)
	if err := os.MkdirAll(filepath.Dir(token), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("local"), 0o600); err != nil {
		t.Fatal(err)
	}

	rep := Run(t.Context(), e, Progress{})
	backend := check(rep, KeyBackend)
	if backend.Status != Skip || backend.Inconclusive || backend.Detail != "nothing queued; delivers to https://otlp.example" {
		t.Fatalf("backend check = %+v", backend)
	}
	var doctorSummary strings.Builder
	RenderSummary(&doctorSummary, rep)
	if got := doctorSummary.String(); !strings.Contains(got, "Setup ready") || strings.Contains(got, "Verification incomplete") {
		t.Fatalf("doctor summary = %q, want Setup ready", got)
	}

	local, err := Local(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	var statusSummary strings.Builder
	RenderSummary(&statusSummary, Build(local.Checks))
	if got := statusSummary.String(); !strings.Contains(got, "Verification incomplete") {
		t.Fatalf("status summary = %q, want Verification incomplete when backend delivery was skipped", got)
	}
}

func TestDoctorRepositoryCheckUsesThePolicyHooksApply(t *testing.T) {
	t.Setenv("TERMA_POLICY_STUB", "")
	for _, tc := range []struct {
		name    string
		policy  config.Policy
		fix     string
		passing bool
	}{
		{"validated, listed", config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/one"}, ProjectID: "p1", FetchedAt: time.Now()}, "", true},
		{"listed but never fetched", config.Policy{Mode: config.ModeRepo, Repositories: []string{"github.com/acme/one"}}, "terma setup", false},
		{"global but never fetched", config.Policy{Mode: config.ModeGlobal}, "terma setup", false},
		{"validated, no repositories", config.Policy{Mode: config.ModeRepo, Repositories: []string{" "}, ProjectID: "p1", FetchedAt: time.Now()}, NoRepositoriesStep, false},
		{"validated, no policy set", config.Policy{Mode: config.ModeRepo, Unset: true, ProjectID: "p1", FetchedAt: time.Now()}, NoPolicyStep, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{} }})
			e.Config.Policy = tc.policy
			c := check(Run(t.Context(), e, Progress{}), KeyProject)
			if (c.Status == Pass) != tc.passing || c.Fix != tc.fix {
				t.Fatalf("repository check = %+v", c)
			}
		})
	}
}

func TestCaptureOffWarnsTheCollectionChecks(t *testing.T) {
	t.Parallel()
	for name, age := range map[string]time.Duration{"fresh": 0, "expired": config.MaxPolicyAge + time.Hour} {
		t.Run(name, func(t *testing.T) {
			r := healthy()
			r.Environment = config.EnvProd
			e := env(t, Probes{Credential: signedIn, Keys: keyed, Relay: func() Relay { return r }, Spool: func() SpoolState { return SpoolState{} }})
			token := claim.TokenPath(e.StateDir)
			if err := os.MkdirAll(filepath.Dir(token), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(token, []byte("local"), 0o600); err != nil {
				t.Fatal(err)
			}
			e.Config.Policy.FetchedAt = time.Now().Add(-age)
			rep := Run(t.Context(), e, Progress{})
			for _, key := range []string{KeyProject, KeyHarness} {
				c := check(rep, key)
				if age == 0 && c.Status != Pass {
					t.Fatalf("%s with a fresh policy: %+v", key, c)
				}
				if age > 0 && (c.Status != Warn || !strings.Contains(c.Detail, "capture is off") || c.Fix != "terma setup") {
					t.Fatalf("%s with capture off: %+v", key, c)
				}
			}
			local, err := Local(t.Context(), e)
			if err != nil {
				t.Fatal(err)
			}
			if off := slices.ContainsFunc(local.Checks, func(c Check) bool { return strings.Contains(c.Detail, "capture is off") }); off != (age > 0) {
				t.Fatalf("status reports capture off = %v, checks %+v", off, local.Checks)
			}
		})
	}
}

func TestDoctorFailsARetiredSignIn(t *testing.T) {
	retired := func() (Credential, error) { return Credential{Email: "dev@example.com", Retired: true}, nil }
	c := check(Run(t.Context(), env(t, Probes{Credential: retired, Spool: func() SpoolState { return SpoolState{} }}), Progress{}), KeyAuth)
	if c.Status != Fail || c.Fix != RetiredFix || !strings.Contains(c.Detail, "update terma and run `terma login`") {
		t.Fatalf("check = %+v", c)
	}
}

func TestDoctorReportsOutboxLosses(t *testing.T) {
	quiet := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{} }})
	if c := check(Run(t.Context(), quiet, Progress{}), KeyOutbox); c.Key != "missing" {
		t.Fatalf("a row with no loss: %+v", c)
	}
	lossy := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{} },
		Relay: func() Relay {
			return Relay{OutboxLosses: map[string]int{"outbox_full": 3, "outbox_expired": 2}, OutboxLossAt: time.Now()}
		}})
	c := check(Run(t.Context(), lossy, Progress{}), KeyOutbox)
	if c.Status != Warn || !strings.Contains(c.Detail, "3 because the outbox was full") || !strings.Contains(c.Detail, "2 older than it keeps them") {
		t.Fatalf("check = %+v", c)
	}
	signedOut := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{} },
		Relay: func() Relay {
			return Relay{OutboxLosses: map[string]int{"signed_out": 4, "unreadable": 1}, OutboxLossAt: time.Now()}
		}})
	c = check(Run(t.Context(), signedOut, Progress{}), KeyOutbox)
	if c.Status != Warn || c.Fix != "terma login" || !strings.Contains(c.Detail, "4 collected while signed out") ||
		!strings.Contains(c.Detail, "1 collected while the sign-in could not be read") {
		t.Fatalf("check = %+v", c)
	}
	unknown := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{} },
		Relay: func() Relay {
			return Relay{OutboxLosses: map[string]int{"account_conflict": 3}, OutboxLossAt: time.Now()}
		}})
	c = check(Run(t.Context(), unknown, Progress{}), KeyOutbox)
	if c.Status != Warn || !strings.Contains(c.Detail, "3 lost as account_conflict") {
		t.Fatalf("check = %+v", c)
	}
	old := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{} },
		Relay: func() Relay {
			return Relay{OutboxLosses: map[string]int{"outbox_expired": 2}, OutboxLossAt: time.Now().Add(-OutboxLossWindow - time.Hour)}
		}})
	if c := check(Run(t.Context(), old, Progress{}), KeyOutbox); c.Key != "missing" {
		t.Fatalf("an old loss still shows: %+v", c)
	}
}

func TestStatusSaysAnUpdateNeedsASignIn(t *testing.T) {
	t.Parallel()
	e := env(t, Probes{Credential: func() (Credential, error) { return Credential{SignInAfterUpdate: true}, nil },
		Spool: func() SpoolState { return SpoolState{} }})
	rep, err := Local(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rep.Rows {
		if row.Label == "Account" {
			if !strings.Contains(row.Value, "terma was updated") || strings.Contains(row.Value, "signed in in") {
				t.Fatalf("Account = %q", row.Value)
			}
			return
		}
	}
	t.Fatal("no Account row")
}

func TestStatusSaysASignInIsRetired(t *testing.T) {
	t.Parallel()
	e := env(t, Probes{Credential: func() (Credential, error) { return Credential{Email: "dev@example.com", Retired: true}, nil },
		Spool: func() SpoolState { return SpoolState{} }, SignInFix: RetiredFix})
	rep, err := Local(t.Context(), e)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rep.Rows {
		if row.Label == "Account" && (!strings.Contains(row.Value, "retired") || !strings.Contains(row.Value, RetiredFix)) {
			t.Fatalf("Account = %q", row.Value)
		}
	}
	named := false
	for _, c := range rep.Checks {
		named = named || c.Status == Fail && c.Fix == RetiredFix
	}
	if !named {
		t.Fatalf("no failing check names %q: %+v", RetiredFix, rep.Checks)
	}
}

func TestARetiredDeliveryIsNoRefusedKey(t *testing.T) {
	t.Parallel()
	if got := failureFix(Failure{ProjectID: "p1", Endpoint: "https://otel", Refused: true, Retired: true}); got != RetiredFix {
		t.Fatalf("fix = %q, want %q", got, RetiredFix)
	}
}

func TestARefusedSignInIsNotCalledARefusedKey(t *testing.T) {
	t.Parallel()
	signIn := failureFix(Failure{ProjectID: "p1", Endpoint: "https://otlp.example", Refused: true, SignInRefused: true})
	if strings.Contains(signIn, "key") || !strings.Contains(signIn, "your account still has access") {
		t.Errorf("a refused sign-in's fix = %q", signIn)
	}
	if token := failureFix(Failure{ProjectID: "p1", Endpoint: "https://otlp.example", Refused: true, TokenRefused: true}); strings.Contains(token, "key") || !strings.Contains(token, "terma login") {
		t.Errorf("a refused token's fix = %q", token)
	}
	if key := failureFix(Failure{ProjectID: "p1", Endpoint: "https://otlp.example", Refused: true, KeyRefused: true}); !strings.Contains(key, "key") {
		t.Errorf("a refused key's fix = %q", key)
	}
}

func TestADeliveryThatFailsAfterAnInterruptionKeepsItsOwnFix(t *testing.T) {
	for want, f := range map[string]Failure{
		RetiredFix:          {ProjectID: "p1", Endpoint: "https://otel", Err: errors.New("SIGN_IN_RETIRED"), Refused: true, Retired: true},
		"check the network": {ProjectID: "p1", Endpoint: "https://otel", Err: errors.New("status 503")},
	} {
		p := Probes{
			Keys:       func(string, string) string { return "key" },
			Credential: func() (Credential, error) { return Credential{Interrupted: true}, nil },
			Spool:      func() SpoolState { return SpoolState{Open: true} },
			Deliver: func(context.Context) (Delivery, error) {
				return Delivery{Err: errors.New("not delivered"), Failures: []Failure{f}}, nil
			},
		}
		rep := Run(t.Context(), env(t, p), Progress{})
		if c := check(rep, KeyAuth); c.Status != Fail || c.Fix != "terma setup" {
			t.Errorf("signed in = %+v, want the interruption named", c)
		}
		if c := check(rep, KeyBackend); c.Status == Skip || !strings.HasPrefix(c.Fix, want) {
			t.Errorf("backend fix = %q, want %q", c.Fix, want)
		}
	}
}

func TestDoctorNamesWhereAnUndeliverableSpoolWouldGo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cfg  config.Config
		want string
	}{
		"a person":     {config.Config{Project: "p1", ProjectID: "p1", ProjectName: config.PersonalProjectName}, "send them to your user profile:"},
		"a server key": {config.Config{Project: "p1", ProjectID: "p1", ProjectName: "Acme Web", ServerKeySignIn: true}, "send them to Acme Web:"},
	} {
		t.Run(name, func(t *testing.T) {
			e := env(t, Probes{Credential: signedIn, Spool: func() SpoolState { return SpoolState{Open: true, Queued: 3} }})
			e.Config = &tc.cfg
			if c := check(Run(t.Context(), e, Progress{}), KeySpool); c.Status != Fail || !strings.Contains(c.Detail, tc.want) {
				t.Fatalf("event spool = %+v, want %q", c, tc.want)
			}
		})
	}
}

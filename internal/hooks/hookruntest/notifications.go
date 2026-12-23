package hookruntest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const NotifyAccount = "1111111111111111"

func NotifyingState(t *testing.T, stateDir, root string, now time.Time) routing.State {
	ServerNotes(t)
	t.Helper()
	st, err := routing.Create(stateDir, "default", NotifyAccount, func(s *routing.State) error {
		_, err := s.Select(routing.Project{
			OrganizationID: "org-a", AuthURL: "https://api.example.com", ProjectID: ProjectID,
			Policy: config.Policy{
				Mode: config.ModeRepo, Repositories: []string{"github.com/acme/" + filepath.Base(root)},
				IncludePrompts: true, IncludeToolContent: true, Revision: 1,
				FetchedAt: now, ProjectID: ProjectID, OrganizationID: "org-a", AuthURL: "https://api.example.com",
			},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := notifications.OptIn(stateDir, now); err != nil {
		t.Fatal(err)
	}
	return st
}

func SeedInbox(t *testing.T, stateDir, harness, sessionID, account string, at time.Time) {
	t.Helper()
	ServerNotes(t)
	s := notifications.Session{Harness: harness, ID: sessionID}
	owner := notifications.Owner{Account: account, Project: ProjectID}
	if _, ok := notifications.Take(stateDir, s, owner, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	prev := 55.0
	err := notifications.Deliver(stateDir, s, owner, []notifications.Notification{
		{ID: "run-score", Type: notifications.TypeSessionScore, CreatedAt: at, Harness: harness, SessionID: sessionID,
			SessionScore: &notifications.Score{Score: 71, DoNext: "State the goal first", PreviousScore: &prev}},
		{ID: "run-cards", Type: notifications.TypeSessionInsights, CreatedAt: at, Harness: harness, SessionID: sessionID,
			SessionInsights: &notifications.Insights{Cards: []notifications.Insight{
				{ID: "c1", Title: "Run the tests", Recommendation: "run go test before finishing", Remediation: "Add a rule to run go test before finishing", RemediationFor: notifications.ForAgent, ActionType: "add_rule"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func Getenv(on bool) func(string) string {
	return func(k string) string {
		if !on && k == notifications.MuteEnv || k == coach.OffEnv {
			return "off"
		}
		return ""
	}
}

func CoachOn(t *testing.T, stateDir string) {
	t.Helper()
	CoachGuide(t, stateDir)
	if _, err := (notifications.Command{Verb: "on"}).Run(stateDir, time.Now(), nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
}

func CoachOnSince(t *testing.T, stateDir string, at time.Time) {
	t.Helper()
	CoachGuide(t, stateDir)
	if err := notifications.OptIn(stateDir, at); err != nil {
		t.Fatal(err)
	}
}

func GuideReachesAnOpenSession(t *testing.T, stateDir string, main func() string, subagents ...func() string) {
	t.Helper()
	const replaces = "This replaces the earlier Terma coach text in this session.\n\n"
	run := func(c notifications.Command) {
		if _, err := c.Run(stateDir, time.Now(), nil, notifications.InAgent); err != nil {
			t.Fatal(err)
		}
	}
	quiet := func(when string) {
		if got := main(); got != "" {
			t.Fatalf("%s the main conversation was given %q", when, got)
		}
	}
	use := func(rule string) {
		path := filepath.Join(t.TempDir(), "coach.md")
		if err := os.WriteFile(path, []byte("<!-- terma-coach version: 10 -->\n<!-- section: core -->\n"+rule+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := coach.UseGuide(stateDir, path); err != nil {
			t.Fatal(err)
		}
		for _, subagent := range subagents {
			if got := subagent(); got != "" {
				t.Fatalf("a subagent was given %q", got)
			}
		}
	}
	if err := notifications.OptIn(stateDir, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	quiet("with no guide downloaded")
	use("First guide.")
	if got := main(); got != "First guide." {
		t.Fatalf("a guide that arrived mid-session = %q", got)
	}
	quiet("after the first guide")
	use("Second guide.")
	if got := main(); got != replaces+"Second guide." {
		t.Fatalf("a guide that changed mid-session = %q", got)
	}
	quiet("after the second guide")
	run(notifications.Command{Verb: "snooze"})
	use("Third guide.")
	quiet("while snoozed")
	run(notifications.Command{Verb: "off"})
	quiet("with the coach off")
	run(notifications.Command{Verb: "on"})
	if got := main(); got != replaces+"Third guide." {
		t.Fatalf("the guide after turning the coach back on = %q", got)
	}
}

func CoachGuide(t *testing.T, stateDir string) coach.Doc {
	t.Helper()
	dir, err := os.Getwd()
	for err == nil {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			break
		}
		if parent := filepath.Dir(dir); parent != dir {
			dir = parent
		} else {
			t.Fatal("no go.mod above the test directory")
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	d, err := coach.UseGuide(stateDir, filepath.Join(dir, "internal", "coach", "testdata", "coach.md"))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func ServerNotes(t *testing.T) {
	t.Helper()
	prev := notifications.ServerNotes
	notifications.ServerNotes = true
	t.Cleanup(func() { notifications.ServerNotes = prev })
}

func CommandReply(note string) string {
	i, j := strings.Index(note, "<<<\n"), strings.LastIndex(note, "\n>>>")
	if !strings.HasPrefix(note, "The person's message just above is a Terma command") || i < 0 || j < i {
		return ""
	}
	return note[i+4 : j]
}

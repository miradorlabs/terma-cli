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
	if err := notifications.SetNudges(stateDir, notifications.NudgesBalanced); err != nil {
		t.Fatal(err)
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

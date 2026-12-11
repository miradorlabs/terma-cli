package hookruntest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const NotifyAccount = "1111111111111111"

func NotifyingState(t *testing.T, stateDir, root string, now time.Time) routing.State {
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
		if !on && k == notifications.MuteEnv {
			return "off"
		}
		return ""
	}
}

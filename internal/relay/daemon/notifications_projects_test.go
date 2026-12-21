package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func TestNotifierStopsOnlyTheSignedOutProjectOfAProfile(t *testing.T) {
	serverNotesOn(t)
	stateDir, now := t.TempDir(), time.Now().UTC().Truncate(time.Second)
	repos := map[string]string{"project-a": "github.com/acme/repo", "project-b": "github.com/acme/other"}
	if _, err := routing.Create(stateDir, "default", notifyAcct, func(s *routing.State) error {
		for _, id := range []string{"project-a", "project-b"} {
			if _, err := s.Select(routing.Project{OrganizationID: "org-a", AuthURL: notifyAuth, ProjectID: id,
				Policy: config.Policy{Mode: config.ModeRepo, Repositories: []string{repos[id]}, Revision: 1, FetchedAt: now,
					ProjectID: id, OrganizationID: "org-a", AuthURL: notifyAuth}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := notifications.OptIn(stateDir, now); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{StateDir: stateDir, ProfileName: "default", Account: notifyAcct, AuthURL: notifyAuth}
	var mu sync.Mutex
	fetched := map[string]int{}
	d := Deps{LoadConfig: func() (*config.Config, error) { return cfg, nil }}
	d.PendingNotifications = func(_ context.Context, _ *config.Config, _ string, p routing.Project, _ notifications.Request) (notifications.Response, error) {
		mu.Lock()
		fetched[p.ProjectID]++
		mu.Unlock()
		if p.ProjectID == "project-a" {
			return notifications.Response{}, &notifications.FetchError{Refusal: notifications.SignedOut, Err: errors.New("403")}
		}
		return notifications.Response{}, nil
	}
	clock := func() time.Time { return now }
	n := &Notifier{Deps: d, StateDir: stateDir, Router: NewProjects(cfg, ProjectsDeps{Now: clock}), Now: clock}
	touch := func() {
		for id, repo := range repos {
			sid := "sess-" + id
			claim.Write(stateDir, sid, claim.Claim{Kind: claim.KindRepository, Repository: config.Repository{Origin: repo}, Profile: "default", Account: notifyAcct}, now)
			if err := os.Chtimes(filepath.Join(claim.Dir(stateDir), claim.ClaimsDir, sid+".json"), now, now); err != nil {
				t.Fatal(err)
			}
			notifications.Take(stateDir, notifications.Session{Harness: "agent", ID: sid}, notifications.Owner{Account: notifyAcct, Project: id}, now)
		}
	}
	for range 4 {
		touch()
		n.Pass(context.Background())
		now = now.Add(time.Minute)
	}
	if fetched["project-a"] != 1 || fetched["project-b"] != 4 {
		t.Errorf("fetched %v; want project-a stopped after its sign-out refusal and project-b polled every pass", fetched)
	}
}

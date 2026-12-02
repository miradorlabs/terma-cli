package e2e

import (
	"testing"
	"time"
)

func TestMachineHooksSendUnlistedWorkToTheGlobalDefault(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		track(t)
		t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithClaude(b), WithRepositories("github.com/acme/repo"), WithGlobalDefault())
		for _, place := range []struct{ name, dir string }{
			{"listed", sb.Repo},
			{"unlisted", sb.newRepo("fork", "git@github.com:someone/repo.git")},
		} {
			t.Run(place.name, func(t *testing.T) {
				sid := sb.claudeWrites(place.dir, place.name+".txt")
				got := sb.Delivered("terma.session.start", sid, 30*time.Second)
				if len(got) == 0 {
					t.Fatalf("the %s session's start never reached a project", place.name)
				}
				want := sb.ProjectID
				if place.name == "unlisted" {
					want = sb.DefaultProject
				}
				for _, l := range got {
					if l.Project != want {
						t.Errorf("the %s session's start went to %q, want %q", place.name, l.Project, want)
					}
				}
			})
		}
	})
}

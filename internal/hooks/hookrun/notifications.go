package hookrun

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func (e Env) notifyingProject(ctx context.Context) (string, bool) {
	if e.ServerKey || e.Account == "" || e.Routing == nil || !e.Routing.Usable() || e.Routing.state.Account != e.Account {
		return "", false
	}
	r, err := e.routeHere(ctx)
	if err != nil || r.dest.d.Outcome != routing.Send {
		return "", false
	}
	t, ok := e.Routing.state.Project(r.dest.d.EnrollmentID)
	return t.ProjectID, ok && t.ProjectID != "" && t.Policy.Notifies(e.Time())
}

func (e Env) TakeNotifications(ctx context.Context, harness, sessionID string, ch notifications.Channels) (notifications.Delivery, bool) {
	project, ok := e.notifyingProject(ctx)
	if !ok {
		return notifications.Delivery{}, false
	}
	owner := notifications.Owner{Account: e.Account, Project: project}
	return notifications.Take(e.StateDir, notifications.Session{Harness: harness, ID: sessionID}, owner, ch, e.Time())
}

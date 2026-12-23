package hookrun

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func (e Env) notifyingProject(ctx context.Context) (string, bool) {
	if e.ServerKey || e.Account == "" || e.Routing == nil || !e.Routing.Usable() || e.Routing.WithholdNotifications || e.Routing.state.Account != e.Account {
		return "", false
	}
	r, err := e.routeHere(ctx)
	if err != nil || r.dest.d.Outcome != routing.Send {
		return "", false
	}
	t, ok := e.Routing.state.Project(r.dest.d.EnrollmentID)
	return t.ProjectID, ok && t.ProjectID != "" && t.Policy.Validated() && !t.Policy.Expired(e.Time())
}

func (e Env) TakeNotifications(ctx context.Context, harness, sessionID string) (notifications.Delivery, bool) {
	if !notifications.ServerNotes || !notifications.Enabled(e.StateDir) {
		return notifications.Delivery{}, false
	}
	project, ok := e.notifyingProject(ctx)
	if !ok {
		return notifications.Delivery{}, false
	}
	owner := notifications.Owner{Account: e.Account, Project: project}
	s := notifications.Session{Harness: harness, ID: sessionID}
	if notifications.EnvMuted(e.Getenv) {
		notifications.Drop(e.StateDir, s, owner, e.Time())
		return notifications.Delivery{}, false
	}
	return notifications.Take(e.StateDir, s, owner, e.Time())
}

func (e Env) NotificationCommand(prompt string) (string, bool) {
	c, ok := notifications.ParseCommand(prompt)
	if !ok || e.StateDir == "" {
		return "", false
	}
	msg, err := c.Run(e.StateDir, e.Time().Local(), e.Getenv, notifications.InAgent)
	if err != nil {
		e.Logf("%v", err)
		return "Terma could not save that setting: " + err.Error(), true
	}
	if c.Verb == "on" && e.Detach != nil {
		e.Detach("", "coach", "guide", "sync")
	}
	if c.Verb == "on" || c.Verb == "help" {
		msg = coach.Join(msg, coach.Missing(e.StateDir, e.CoachAccount(), e.Getenv, e.Time()))
	}
	return msg, true
}

package hookrun

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func (e Env) OpenCoach(harness, sessionID string) (coach.Session, bool) {
	account := e.CoachAccount()
	if account == sendas.AccountUnreadable {
		return coach.Session{}, false
	}
	return coach.Open(e.StateDir, account, e.Getenv, harness, sessionID, e.Time())
}

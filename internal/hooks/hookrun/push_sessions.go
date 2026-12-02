package hookrun

import (
	"slices"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

func pushedLists(commits []gitx.PushedCommit) (shas []string, sessions, all []trailer.Trailer) {
	listed := min(len(commits), MaxPushCommits)
	shas = make([]string, 0, listed)
	var stamped []trailer.Trailer
	for i, c := range commits {
		if i < listed {
			shas = append(shas, c.SHA)
		}
		for _, t := range trailer.Parse(c.Trailers, "") {
			if session.ValidID(t.SessionID) {
				stamped = append(stamped, t)
				if i < listed {
					sessions = append(sessions, t)
				}
			}
		}
	}
	sessions = uniqueSessions(sessions)
	return shas, sessions[:min(len(sessions), maxPushSessions)], uniqueSessions(stamped)
}

func (rec pushRecord) lane() spool.Lane {
	if rec.Event.Account == "" && !rec.Event.NoPerson {
		return spool.Lane{Lost: sendas.LostUnreadable}
	}
	return spool.Lane{Account: rec.Event.Account, NoPerson: rec.Event.NoPerson}
}

func pushLane(own spool.Lane, store *session.Store, sessions []trailer.Trailer) (spool.Lane, bool) {
	var first []string
	for i, t := range sessions {
		account := accountsOf(store, []trailer.Trailer{t})
		if i == 0 {
			first = account
		}
		if _, ok := recordLane(own, append(slices.Clip(first), account...)); !ok {
			return spool.Lane{}, false
		}
	}
	return recordLane(own, first)
}

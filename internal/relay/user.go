package relay

import "github.com/miradorlabs/terma-cli/internal/semconv"

var userSafeKeys = []string{semconv.TermaUserIDKey}

func nameUser(p *part, pol Policy) {
	unstamp(p, semconv.TermaUserIDKey)
	if pol.User != "" && p.account != "" && p.account == pol.UserAccount {
		stamp(p, semconv.TermaUserIDKey, pol.User)
	}
}

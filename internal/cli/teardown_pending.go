package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type undelivered struct {
	events, records int
	unread          bool
}

func (app *App) undelivered() undelivered {
	var u undelivered
	if !app.stateReady() {
		return u
	}
	var spoolErr, outboxErr error
	if _, spoolErr = os.Stat(filepath.Join(app.stateDir, spool.Dir)); spoolErr == nil {
		if s := app.openSpool(); s != nil {
			u.events, _, spoolErr = s.Pending()
		} else {
			u.unread = true
		}
	}
	u.records, outboxErr = relay.PendingRecords(filepath.Join(claim.Dir(app.stateDir), relay.OutboxDir))
	u.unread = u.unread || outboxErr != nil || spoolErr != nil && !errors.Is(spoolErr, os.ErrNotExist)
	return u
}

func (u undelivered) any() bool { return u.events+u.records > 0 || u.unread }

func (u undelivered) String() string {
	var parts []string
	if u.events > 0 {
		parts = append(parts, fmt.Sprintf("%d hook event%s", u.events, plural(u.events)))
	}
	if u.records > 0 {
		parts = append(parts, fmt.Sprintf("%d telemetry record%s", u.records, plural(u.records)))
	}
	count := strings.Join(parts, " and ")
	if !u.unread {
		return count
	}
	if count == "" {
		count = "an unknown number of hook events and telemetry records"
	}
	return count + " (part of the queue could not be read, so there may be more)"
}

func (app *App) warnUndelivered(out io.Writer) {
	if u := app.undelivered(); u.any() {
		fmt.Fprintf(out, "! Not sent yet: %s. Teardown deletes what is still waiting. To send it first, run `terma doctor` instead: it sends the hook events now and says what stops them, while the relay sends its records by itself. Then run `terma teardown`.\n", u)
	}
}

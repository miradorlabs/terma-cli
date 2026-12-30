package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type undelivered struct{ events, records int }

func (app *App) undelivered() undelivered {
	var u undelivered
	if app.stateDir == "" {
		return u
	}
	if _, err := os.Stat(filepath.Join(app.stateDir, spool.Dir)); err == nil {
		if s := app.openSpool(); s != nil {
			u.events, _, _ = s.Pending()
		}
	}
	u.records = relay.PendingRecords(filepath.Join(claim.Dir(app.stateDir), relay.OutboxDir))
	return u
}

func (u undelivered) any() bool { return u.events+u.records > 0 }

func (u undelivered) String() string {
	var parts []string
	if u.events > 0 {
		parts = append(parts, fmt.Sprintf("%d hook event%s", u.events, plural(u.events)))
	}
	if u.records > 0 {
		parts = append(parts, fmt.Sprintf("%d telemetry record%s", u.records, plural(u.records)))
	}
	return strings.Join(parts, " and ")
}

func (app *App) warnUndelivered(out io.Writer) {
	if u := app.undelivered(); u.any() {
		fmt.Fprintf(out, "! Not sent yet: %s. Teardown deletes what is still waiting. To send it first, run `terma doctor` instead: it sends the hook events now and says what stops them, while the relay sends its records by itself. Then run `terma teardown`.\n", u)
	}
}

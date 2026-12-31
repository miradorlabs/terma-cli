package doctor

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestRelayCheckWithoutSystemdNamesAFixThatWorks(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*Relay)
		fix    string
	}{
		"systemd runs":                    {func(*Relay) {}, "terma setup"},
		"no systemd":                      {func(r *Relay) { r.ServiceUnavailable = true }, "terma setup --relay-service off"},
		"no systemd, stale unit":          {func(r *Relay) { r.ServiceUnavailable, r.ServiceCurrent = true, false }, "terma setup --relay-service off"},
		"no systemd, the fix was applied": {func(r *Relay) { r.ServiceUnavailable, r.ServiceInstalled, r.ServiceCurrent = true, false, false }, ""},
	} {
		r := healthy()
		r.HookStarted = true
		tc.change(&r)
		c := RelayCheck(agents.New(), r, keyed, "proj_x", "dev", nil, "terma setup")
		if c.Fix != tc.fix || (tc.fix == "") != (c.Status == Pass) {
			t.Errorf("%s: %+v, want the fix %q", name, c, tc.fix)
		}
		if strings.Contains(c.Detail, "--relay-service on") {
			t.Errorf("%s: advises the service: %q", name, c.Detail)
		}
		if strings.HasSuffix(tc.fix, "off") && !strings.Contains(c.Detail, "systemd is not running") {
			t.Errorf("%s: detail %q", name, c.Detail)
		}
	}
}

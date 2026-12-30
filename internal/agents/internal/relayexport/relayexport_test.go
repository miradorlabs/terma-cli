package relayexport

import (
	"strings"
	"testing"
)

func TestRelayedKnowsATermaRelayFromACollector(t *testing.T) {
	token := strings.Repeat("0123456789abcdef", 3)
	for data, want := range map[string]bool{
		`endpoint = "http://127.0.0.1:43180/v1/logs", headers = { Authorization = "Bearer ` + token + `" }`: true,
		"OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4319/" + token:                                        true,
		`"http://[::1]:4319/` + token + `/v1/traces"`:                                                       true,
		`"otelHeadersHelper": "[ -x '/b/terma' ] && '/b/terma' relay auth-header --json || echo '{}'"`:      true,
		`endpoint = "http://127.0.0.1:4318/v1/logs"`:                                                        false,
		`"http://localhost:4318", "MY_KEY": "` + token + `"`:                                                false,
		`endpoint = "http://127.0.0.1:4318", headers = { Authorization = "Bearer mine" }`:                   false,
	} {
		if got := Relayed([]byte(data)); got != want {
			t.Errorf("Relayed(%s) = %v, want %v", data, got, want)
		}
	}
}

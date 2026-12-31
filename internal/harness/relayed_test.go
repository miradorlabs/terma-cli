package harness

import (
	"maps"
	"slices"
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

// What a connect replaced goes back, unless it was another terma relay's exporter: none of
// those settings do, and the record keeps them. A collector's own token elsewhere is no relay's.
func TestApplyWithholdsARelaysExporter(t *testing.T) {
	token := strings.Repeat("0123456789abcdef", 3)
	ours := map[string]string{EnvOTLPEndpoint: "http://127.0.0.1:43180", EnvOTLPHeaders: "Authorization=Bearer ours", "OTEL_LOGS_EXPORTER": "otlp"}
	for name, tc := range map[string]struct {
		before   map[string]string
		restored bool
	}{
		"a relay":                     {map[string]string{EnvOTLPEndpoint: "http://127.0.0.1:43181", EnvOTLPHeaders: "Authorization=Bearer " + token, "OTEL_LOGS_EXPORTER": "console"}, false},
		"a remote collector":          {map[string]string{EnvOTLPEndpoint: "https://a.example", EnvOTLPHeaders: "Authorization=Bearer " + token, "OTEL_LOGS_EXPORTER": "console"}, true},
		"a collector on this machine": {map[string]string{EnvOTLPEndpoint: "http://localhost:4318", EnvOTLPHeaders: "Authorization=Bearer mine", "OTEL_LOGS_EXPORTER": "console"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			j := NewJournal("x", "/x", tc.before, ours, nil, nil, nil)
			env := maps.Clone(ours)
			result, remaining := j.Apply(env)
			want := map[string]string{}
			if tc.restored {
				want = tc.before
			}
			if !maps.Equal(env, want) || (len(result.Withheld) == 0) != tc.restored || remaining.Empty() != tc.restored {
				t.Errorf("env = %v, want %v; withheld %v", env, want, result.Withheld)
			}
			for _, key := range result.Withheld {
				if kept := remaining.Previous[key]; kept == nil || *kept != tc.before[key] {
					t.Errorf("the record lost %s", key)
				}
			}
		})
	}
}

// A second record never replaces an earlier one, which can be all that has a credential.
func TestRetireKeepsEarlierRecords(t *testing.T) {
	dir := t.TempDir()
	for _, value := range []string{"first", "second"} {
		j := &Journal{Harness: "x", ConfigPath: "/x", Cleared: map[string]string{EnvOTLPHeaders: value}}
		if _, err := j.Retire(dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (&Journal{Harness: "x", ConfigPath: "/restored"}).Retire(dir); err != nil {
		t.Fatal(err)
	}
	if paths := RetiredPaths(dir, "x"); len(paths) != 3 {
		t.Errorf("retired paths = %v", paths)
	}
	if err := ForgetRestored(dir); err != nil {
		t.Fatal(err)
	}
	if paths := RetiredPaths(dir, "x"); !slices.Equal(paths, []string{"/x", "/x"}) {
		t.Errorf("retired paths once done = %v", paths)
	}
}

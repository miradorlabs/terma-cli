package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

// The record is found by any path to the settings, and gives back the line connect replaced.
func TestRemoveStatusLineThroughALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	c, path := claudeIn(t, `{"statusLine":{"type":"command","command":"my-line"}}`)
	if _, err := c.InstallStatusLine(); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "claude")
	if err := os.Symlink(filepath.Dir(path), link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", link)
	if changed, err := c.RemoveStatusLine(); err != nil || !changed {
		t.Fatalf("remove: %v, %v", changed, err)
	}
	if sl := statusLineOf(t, path); sl["command"] != "my-line" {
		t.Errorf("status line = %v, want the developer's", sl)
	}
	if recs, err := loadStatusLineRecords(c.dir); err != nil || len(recs) != 0 {
		t.Errorf("records left: %v, %v", recs, err)
	}
}

// The record is all that is left of a line that was not put back: it goes only once it holds none.
func TestRemoveStatusLineKeepsAnUnrestoredRecord(t *testing.T) {
	for before, kept := range map[string]int{`{"statusLine":{"type":"command","command":"my-line"}}`: 1, `{}`: 0} {
		c, path := claudeIn(t, before)
		if _, err := c.InstallStatusLine(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"model":"opus"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if changed, err := c.RemoveStatusLine(); err != nil || changed {
			t.Fatalf("remove: %v, %v", changed, err)
		}
		if recs, err := loadStatusLineRecords(c.dir); err != nil || len(recs) != kept {
			t.Errorf("before %s: %d records, want %d (%v)", before, len(recs), kept, err)
		}
	}
}

// A credential from before the connect is put back only beside the endpoint of that time.
func TestDisconnectWithholdsACredentialFromAnotherEndpoint(t *testing.T) {
	const headers, helper = "Authorization=Bearer mine", "/usr/local/bin/mine.sh"
	for name, tc := range map[string]struct {
		edit     func(env map[string]any)
		restored bool
	}{
		"unchanged":         {func(map[string]any) {}, true},
		"endpoint edited":   {func(env map[string]any) { env[harness.EnvOTLPEndpoint] = "https://b.example" }, false},
		"endpoint deleted":  {func(env map[string]any) { delete(env, harness.EnvOTLPEndpoint) }, false},
		"a signal's joined": {func(env map[string]any) { env["OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"] = "https://b.example" }, false},
	} {
		for _, withHelper := range []bool{false, true} {
			t.Run(name+map[bool]string{false: " headers", true: " helper"}[withHelper], func(t *testing.T) {
				before := map[string]any{"model": "opus", "env": map[string]any{harness.EnvOTLPEndpoint: "https://a.example", harness.EnvOTLPHeaders: headers}}
				if withHelper {
					before = map[string]any{"model": "opus", "env": map[string]any{harness.EnvOTLPEndpoint: "https://a.example"}, "otelHeadersHelper": helper}
				}
				data, _ := json.Marshal(before)
				c, path := claudeIn(t, string(data))
				e := helperExporter(t, c)
				if !withHelper {
					e.HelperPath = ""
				}
				if err := c.Connect(e, true); err != nil {
					t.Fatal(err)
				}
				doc := readJSON(t, path)
				env := doc["env"].(map[string]any)
				tc.edit(env)
				data, _ = json.Marshal(doc)
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				result, err := c.Disconnect()
				if err != nil {
					t.Fatal(err)
				}
				doc = readJSON(t, path)
				env, _ = doc["env"].(map[string]any)
				key, got, want := harness.EnvOTLPHeaders, env[harness.EnvOTLPHeaders], any(headers)
				if withHelper {
					key, got, want = "otelHeadersHelper", doc["otelHeadersHelper"], helper
				}
				if !tc.restored {
					want = nil
				}
				if got != want {
					t.Errorf("%s = %v, want %v", key, got, want)
				}
				if withheld := slices.Contains(result.Withheld, key); withheld == tc.restored {
					t.Errorf("withheld = %v", result.Withheld)
				}
				j, err := harness.LoadJournal(c.dir, c.Name(), path)
				if err != nil || j != nil {
					t.Errorf("a journal is left, which 0.4 puts back: %v, %v", j, err)
				}
				entries, _ := os.ReadDir(result.Record)
				if len(entries) != 1 {
					t.Fatalf("%d records, want 1", len(entries))
				}
				record := filepath.Join(result.Record, entries[0].Name())
				if data, err := os.ReadFile(record); err != nil || strings.Contains(string(data), "mine") == tc.restored {
					t.Errorf("record = %s, %v", data, err)
				}
				if info, err := os.Stat(record); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
					t.Errorf("record's mode: %v, %v", info.Mode(), err)
				}
				if err := harness.ForgetRestored(c.dir); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(record); (err == nil) == tc.restored {
					t.Errorf("record kept = %t, want %t", err == nil, !tc.restored)
				}
			})
		}
	}
}

// Setup takes a signal's own headers out of the way of its own. They come back beside the
// endpoint they were for, and to no journal for a newer terma to put beside another.
func TestDisconnectWithholdsASignalsHeaders(t *testing.T) {
	const key = "OTEL_EXPORTER_OTLP_LOGS_HEADERS"
	for _, edited := range []bool{false, true} {
		c, path := claudeIn(t, `{"env":{"OTEL_EXPORTER_OTLP_ENDPOINT":"https://a.example","`+key+`":"A=mine"}}`)
		if err := c.Connect(fullExporter(), true); err != nil {
			t.Fatal(err)
		}
		doc := readJSON(t, path)
		if edited {
			doc["env"].(map[string]any)[harness.EnvOTLPEndpoint] = "https://b.example"
		}
		data, _ := json.Marshal(doc)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Disconnect(); err != nil {
			t.Fatal(err)
		}
		_, back := readJSON(t, path)["env"].(map[string]any)[key]
		j, err := harness.LoadJournal(c.dir, c.Name(), path)
		if back == edited || j != nil || err != nil {
			t.Errorf("edited %t: headers back = %t, journal = %v, %v", edited, back, j, err)
		}
	}
}

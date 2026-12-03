package muse

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func FuzzMuseSessionParser(f *testing.F) {
	seed, err := os.ReadFile(fixturePath())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed, uint32(len(seed)/2))
	lines := strings.SplitAfter(string(seed), "\n")
	for i := 0; i+3 < len(lines); i += 5 {
		f.Add([]byte(strings.Join(lines[i:i+4], "")), uint32(7*i))
	}
	for _, s := range []string{
		`{"schema_version":2,"payload_type":"runtime.session"}` + "\n",
		`{"retained_frame":"x","children":[{"record_json":"{\"retained_frame\":\"y\",\"children\":[]}"}]}` + "\n",
		`{"schema_version":1,"id":"a","stream":{"id":"` + fixtureRoot + `"},"sequence":1,"recorded_at":5,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"r","event":{"kind":"model_completed","usage":{"input_tokens":-3,"output_tokens":1.5},"finish_reason":null}}}` + "\n",
		`{"schema_version":1,"id":"b","stream":{"id":"` + fixtureRoot + `"},"sequence":2,"recorded_at":6,"payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","run_id":"r","event":{"kind":"assistant_tool_calls_committed","tool_calls":[{"call_id":"c","name":"apply_patch","args":"{\"patch\":\"*** Begin Patch\\n*** Update File: ../x\\n\"}"},{"call_id":"d","name":"bash","args":"[1]"}]}}}` + "\n",
		"\xff\xfe{\"schema_version\":1}\n{\"truncated",
	} {
		f.Add([]byte(s), uint32(3))
	}
	f.Fuzz(func(t *testing.T, data []byte, cut uint32) {
		if len(data) > 1<<20 {
			return
		}
		dir := filepath.Join(t.TempDir(), fixtureRoot)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, sessionFile)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		all := contentRule{prompts: true, tools: true, admit: admitAll}
		want := eventKeys(fullRead(t, all, path))
		for _, e := range fullRead(t, contentRule{admit: admitAll}, path) {
			if e.Name == semconv.TermaAssistantMessageEvent || e.Name == semconv.TermaToolResultEvent {
				t.Fatalf("metadata only sent %s", e.Name)
			}
			for _, k := range []string{semconv.TermaMessageTextKey, semconv.GenAIToolCallArgumentsKey, semconv.GenAIToolCallResultKey} {
				if _, ok := e.Attrs[k]; ok {
					t.Fatalf("metadata only sent %s on %s", k, e.Name)
				}
			}
		}
		at := int(cut % uint32(len(data)+1))
		if err := os.WriteFile(path, data[:at], 0o600); err != nil {
			t.Fatal(err)
		}
		col := &collector{}
		c := sweepOnce(t, newCursor(), all, path, col)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		sweepOnce(t, c, all, path, col)
		if got := eventKeys(col.events); !slices.Equal(got, want) {
			t.Fatalf("a read split at byte %d sent\n%v\none full read sent\n%v", at, got, want)
		}
	})
}

package e2e

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRelayMuse(t *testing.T) {
	forEachMuse(t, func(t *testing.T, b Binary) {
		track(t)
		sb := New(t, Isolated)
		var calls atomic.Int32
		provider := httptest.NewServer(museProvider(&calls, []museCall{
			{"muse.write_file", map[string]any{"path": "muse-note.txt", "content": "TERMA_MUSE_FILE\n"}},
			{"muse.read_file", map[string]any{"path": "muse-note.txt"}},
		}))
		t.Cleanup(provider.Close)
		sb.UseMuse(b)
		sb.SetupAgents = append(sb.SetupAgents, "muse")
		sb.Setup(nil, "--project", sb.ProjectID, "--harness", sb.setupList())
		settings, err := os.ReadFile(filepath.Join(sb.Home, ".config", "muse", "settings.json"))
		if err != nil || !strings.Contains(string(settings), "XDG_DATA_HOME='"+sb.museData()+"'") ||
			!strings.Contains(string(settings), "hook --user muse-stop") {
			t.Fatalf("setup wrote no clean-environment Muse hooks: %v\n%s", err, settings)
		}
		sb.Receiver.Reset()

		const prompt = "Write the note. TERMA_MUSE_PROMPT"
		sb.MuseRun(provider.URL, sb.Repo, prompt)
		if calls.Load() < 3 {
			t.Fatalf("muse made %d model calls, so the turn proves nothing", calls.Load())
		}
		want := map[string]bool{"terma.session.start": false, "terma.user.message": false, "terma.model_call": false,
			"terma.tool.call": false, "terma.files.touched": false, "terma.assistant.message": false}
		sb.Receiver.WaitLogs(30*time.Second, func(l LogRecord) bool {
			if l.Attrs["gen_ai.main_agent.name"] != "muse" {
				return false
			}
			if _, ok := want[l.EventName]; ok {
				want[l.EventName] = true
			}
			for _, seen := range want {
				if !seen {
					return false
				}
			}
			return true
		})
		for name, seen := range want {
			if !seen {
				t.Errorf("no %s from Muse reached the receiver", name)
			}
		}
		for _, l := range sb.Receiver.Logs() {
			switch {
			case l.EventName == "terma.user.message" && !strings.Contains(l.Attrs["terma.message.text"], "TERMA_MUSE_PROMPT"):
				t.Errorf("the prompt's text did not arrive: %v", l.Attrs)
			case l.EventName == "terma.files.touched" && !strings.Contains(l.Attrs["terma.files.paths"], "muse-note.txt"):
				t.Errorf("files touched %v", l.Attrs)
			}
		}
	})
}

package e2e

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRelayAntigravity(t *testing.T) {
	forEachAntigravity(t, func(t *testing.T, b Binary) {
		ProvesAll(t, b, "relay.telemetry")
		for _, pol := range []struct {
			name           string
			prompts, tools bool
		}{
			{"everything", true, true},
			{"prompts withheld", false, true},
			{"tool content withheld", true, false},
			{"both withheld", false, false},
		} {
			t.Run(pol.name, func(t *testing.T) {
				Proves(t, b.Harness, b.Version, map[bool]string{true: "relay.content_allowed", false: "relay.content_withheld"}[pol.prompts && pol.tools])
				if pol.prompts && pol.tools {
					Proves(t, b.Harness, b.Version, "global.commits")
				}
				track(t)
				sb := New(t, Isolated)
				var calls atomic.Int32
				target := filepath.Join(sb.Repo, "agy-new.txt")
				provider := httptest.NewServer(antigravityProvider(&calls,
					antigravityCall{name: "write_file", args: map[string]any{"Path": target, "Content": "TERMA_AGY_WRITE\n", "Overwrite": true}},
					antigravityCall{name: "run_command", args: antigravityShellArgs(printJoined("TERMA_AGY_TOOL_", "OUTPUT"))},
				))
				t.Cleanup(provider.Close)
				sb.UseAntigravity(b, provider.URL)
				acct := sb.StartAccount()
				acct.withholdPrompts.Store(!pol.prompts)
				acct.withholdTools.Store(!pol.tools)
				sb.SetupAgents = append(sb.SetupAgents, "antigravity")
				sb.Setup(nil, "--project", sb.ProjectID, "--harness", sb.setupList())
				sb.Receiver.Reset()
				hooks, err := os.ReadFile(filepath.Join(sb.Home, ".gemini", "config", "hooks.json"))
				if err != nil || !strings.Contains(string(hooks), "hook --user antigravity-stop") {
					t.Fatalf("terma setup wrote no agy hooks: %v\n%s", err, hooks)
				}
				settings, err := os.ReadFile(filepath.Join(sb.Home, ".gemini", "antigravity-cli", "settings.json"))
				if err != nil || !strings.Contains(string(settings), `"modelProvider"`) || runtime.GOOS != "windows" && !strings.Contains(string(settings), "antigravity-statusline") {
					t.Fatalf("agy settings after setup: %v\n%s", err, settings)
				}
				sid := sb.AntigravityRun(b, sb.Repo, "Make the change. TERMA_AGY_PROMPT")
				if data, err := os.ReadFile(target); err != nil || string(data) != "TERMA_AGY_WRITE\n" {
					t.Fatalf("agy-new.txt = %q, %v", data, err)
				}
				starts := sb.Delivered("terma.session.start", sid, 30*time.Second)
				if len(starts) == 0 {
					t.Fatalf("no terma.session.start delivered for %s (hooks: %d stops)", sid, len(sb.HookPayloads("antigravity-stop")))
				}
				if got := starts[0].Attrs["gen_ai.main_agent.name"]; got != "antigravity" {
					t.Errorf("gen_ai.main_agent.name = %q, want antigravity", got)
				}
				if got := starts[0].Attrs["terma.main_agent.version"]; got != b.Version && (runtime.GOOS != "windows" || got != "") {
					t.Errorf("terma.main_agent.version = %q, want %q", got, b.Version)
				}
				if len(sb.Delivered("terma.model_call", sid, 30*time.Second)) == 0 {
					t.Errorf("no terma.model_call delivered for %s", sid)
				}
				if len(sb.Delivered("terma.files.touched", sid, 10*time.Second)) == 0 {
					t.Errorf("no terma.files.touched delivered for %s", sid)
				}
				var tools []string
				for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
					tools = nil
					for _, l := range sb.Receiver.Logs() {
						if l.Attrs["session.id"] == sid && l.EventName == "terma.tool.call" {
							tools = append(tools, l.Attrs["gen_ai.tool.name"])
						}
					}
					if (slices.Contains(tools, "write_file") && slices.Contains(tools, "run_command")) || time.Now().After(deadline) {
						break
					}
				}
				for _, want := range []string{"write_file", "run_command"} {
					if !slices.Contains(tools, want) {
						t.Errorf("tool calls %v lack %s", tools, want)
					}
				}
				e := sb.Receiver.evidence()
				if leaked := leakedFieldsOf(e, "TERMA_AGY_PROMPT"); (len(leaked) > 0) != pol.prompts {
					t.Errorf("prompt arrived in %v under prompts=%v", leaked, pol.prompts)
				}
				if leaked := leakedFieldsOf(e, "TERMA_TELEMETRY_REPLY"); (len(leaked) > 0) != pol.prompts {
					t.Errorf("reply arrived in %v under prompts=%v", leaked, pol.prompts)
				}
				for _, marker := range []string{"TERMA_AGY_TOOL_OUTPUT", "TERMA_AGY_WRITE"} {
					if leaked := leakedFieldsOf(e, marker); (len(leaked) > 0) != pol.tools {
						t.Errorf("tool content %s arrived in %v under tools=%v", marker, leaked, pol.tools)
					}
				}
				if pol.prompts && pol.tools {
					msg := sb.Commit("add agy-new.txt")
					if !strings.Contains(msg, "Agent-Session-Id: "+sid) || !strings.Contains(msg, "Agent-Tool: antigravity") {
						t.Errorf("commit not stamped with conversation %s:\n%s", sid, msg)
					}
				}
			})
		}
	})
}

func TestRelayAntigravityOnlyOptedIn(t *testing.T) {
	forEachAntigravity(t, func(t *testing.T, b Binary) {
		ProvesAll(t, b, "relay.only_opted_in")
		for _, place := range []string{"no repository", "uncollected repository"} {
			t.Run(place, func(t *testing.T) {
				track(t)
				sb := New(t, Isolated)
				var calls atomic.Int32
				provider := httptest.NewServer(antigravityProvider(&calls))
				t.Cleanup(provider.Close)
				sb.UseAntigravity(b, provider.URL)
				sb.SetupAgents = append(sb.SetupAgents, "antigravity")
				sb.Setup(nil, "--project", sb.ProjectID, "--harness", sb.setupList())
				sb.Receiver.Reset()
				dir := filepath.Join(sb.Dir, "personal")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if place == "uncollected repository" {
					sb.gitIn(dir, "init", "-q", "-b", "main")
					sb.gitIn(dir, "remote", "add", "origin", "https://github.com/someone/uncollected.git")
				}
				sid := sb.AntigravityRun(b, dir, "TERMA_PERSONAL_WORK")
				var stops []map[string]any
				stopSeen := false
				for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
					stops = sb.HookPayloads("antigravity-stop")
					stopSeen = slices.ContainsFunc(stops, func(p map[string]any) bool { return p["conversationId"] == sid })
					if stopSeen || time.Now().After(deadline) {
						break
					}
				}
				if !stopSeen {
					t.Errorf("agy Stop hook did not fire for %s, so the control proves nothing (stops=%d)", sid, len(stops))
				}
				sb.terma(sb.Repo, "spool", "flush", "--force")
				for _, l := range sb.Receiver.Logs() {
					if l.Resource["service.name"] == "terma-cli" && l.Attrs["session.id"] == sid {
						t.Errorf("antigravity in %s reached upstream: %s %v", place, l.EventName, l.Attrs)
					}
				}
				if leaked := leakedFieldsOf(sb.Receiver.evidence(), "TERMA_PERSONAL_WORK"); len(leaked) > 0 {
					t.Errorf("antigravity in %s leaked prompt to upstream: %v", place, leaked)
				}
			})
		}
	})
}

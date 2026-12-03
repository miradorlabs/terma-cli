package e2e

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const piPackage = "@earendil-works/pi-coding-agent"

const piScope = "terma-pi"

func forEachPi(t *testing.T, run func(t *testing.T, b Binary)) {
	t.Helper()
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	skipUnlessSelected(t, "pi")
	spec := cmp.Or(os.Getenv("TERMA_E2E_PI_VERSIONS"), "installed")
	builds := resolve(t, "pi", spec, func() ([]string, error) { return npmReleases(piPackage) }, ensureNpmBuild("pi", piPackage, "pi"))
	if len(builds) == 0 {
		Record(t.Name(), "not run", "pi is not installed")
		t.Skip("pi is not installed")
	}
	for _, b := range builds {
		t.Run(b.Label(), func(t *testing.T) { scenarioOfBuild(t, b); run(t, b) })
	}
}

func (sb *Sandbox) piAgentDir() string { return filepath.Join(sb.Home, ".pi", "agent") }

func (sb *Sandbox) UsePiProvider(url string) {
	cfg := map[string]any{"providers": map[string]any{"fake": map[string]any{
		"baseUrl": url + "/v1", "api": "openai-completions", "apiKey": "synthetic",
		"models": []any{map[string]any{"id": "m"}},
	}}}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	sb.writeAbs(filepath.Join(sb.piAgentDir(), "models.json"), string(data)+"\n")
}

func (sb *Sandbox) UsePiScript(failFirst int, convs ...openCodeConversation) {
	scripted := openCodeConversationProvider(convs)
	var failed atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") && int(failed.Add(1)) <= failFirst {
			http.Error(w, `{"error":{"message":"scripted outage TERMA_PI_ERROR"}}`, http.StatusInternalServerError)
			return
		}
		scripted.ServeHTTP(w, r)
	}))
	sb.T.Cleanup(provider.Close)
	sb.UsePiProvider(provider.URL)
}

func piCall(id, name string, args map[string]any) openCodeStep {
	return openCodeStep{calls: []openCodeCall{{id: id, name: name, args: args}}}
}

func (sb *Sandbox) UsePi(b Binary) string {
	t := sb.T
	t.Helper()
	link := filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "pi")
	if _, err := os.Lstat(link); err != nil {
		if err := os.Symlink(b.Path, link); err != nil {
			t.Fatal(err)
		}
	}
	sb.SetupAgents = append(sb.SetupAgents, "pi")
	sb.RelayAgents = append(sb.RelayAgents, "pi")
	out := sb.Setup(nil, "--project", sb.ProjectID, "--harness", sb.setupList())
	if !slices.Contains(sb.recordedHarnesses(), "pi") {
		t.Fatalf("terma setup --harness %s did not record Pi: %v\n%s", sb.setupList(), sb.recordedHarnesses(), out)
	}
	sb.Receiver.Reset()
	return out
}

func piRelayIn(sb *Sandbox, b Binary, o RelayOptions, convs ...openCodeConversation) *Sandbox {
	sb.UsePiScript(0, convs...)
	sb.UsePi(b)
	o.Start = true
	sb.UseRelay(o)
	return sb
}

func (sb *Sandbox) UsePiExtensionDirect() {
	sb.T.Helper()
	sb.writePiExtension(filepath.Join(sb.piAgentDir(), "extensions", "terma.ts"))
}

func (sb *Sandbox) writePiExtension(path string) {
	t := sb.T
	t.Helper()
	tmpl, err := os.ReadFile(filepath.Join("..", "..", "internal", "agents", "pi", "terma.ts"))
	if err != nil {
		t.Fatal(err)
	}
	const marker = "const CONFIG: TermaConfig | null = null /* terma:config */"
	cfg, _ := json.Marshal(map[string]any{
		"version": 1, "endpoint": sb.Receiver.URL(), "headers": map[string]string{"Authorization": "Bearer " + liveKey},
		"includePrompts": true, "includeToolContent": true, "hookCommand": []string{sb.Terma, "hook"},
	})
	if !bytes.Contains(tmpl, []byte(marker)) {
		t.Fatal("the Pi extension template has no configuration line")
	}
	sb.writeAbs(path, strings.Replace(string(tmpl), marker, "const CONFIG: TermaConfig | null = "+string(cfg)+" /* terma:config */", 1))
}

func (sb *Sandbox) PiRun(b Binary, dir, prompt string, flags ...string) string {
	t := sb.T
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	args := append([]string{"-p", "--model", "fake/m", "--offline", "--no-context-files", "--no-skills"}, flags...)
	cmd := exec.CommandContext(ctx, b.Path, append(args, prompt)...)
	cmd.Dir = dir
	cmd.Env = append(sb.termaEnv(), "PI_CODING_AGENT_DIR="+sb.piAgentDir())
	cmd.Stdin = nil
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("pi -p: %v\n%s", err, out.String())
	}
	return out.String()
}

func (sb *Sandbox) PiSession(b Binary, dir, prompt string, flags ...string) string {
	t := sb.T
	t.Helper()
	var after time.Time
	for _, e := range sb.Events("terma.session.start", "") {
		if e.Time.After(after) {
			after = e.Time
		}
	}
	sb.PiRun(b, dir, prompt, flags...)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if e, ok := startAfter(sb.Events("terma.session.start", ""), after); ok {
			return e.SessionID
		}
		if time.Now().After(deadline) {
			t.Fatalf("Pi announced no session for %q; spool: %+v", prompt, sb.Spool())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func startAfter(events []Event, after time.Time) (Event, bool) {
	var first Event
	found := false
	for _, e := range events {
		if e.Time.After(after) && (!found || e.Time.Before(first.Time)) {
			first, found = e, true
		}
	}
	return first, found
}

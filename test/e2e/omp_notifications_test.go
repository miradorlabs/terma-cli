package e2e

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"
)

func TestOmpNotificationCommandAndTangent(t *testing.T) {
	forEachOmp(t, func(t *testing.T, b Binary) {
		sb := New(t, Isolated)
		sb.RelayAgents = []string{"omp"}
		var leaked, control atomic.Bool
		reply := openAIChatProvider(new(atomic.Int32))
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if bytes.Contains(body, []byte(`"terma coach on"`)) {
				leaked.Store(true)
			}
			if bytes.Contains(body, []byte("OMP_CONTROL_PROMPT")) {
				control.Store(true)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			reply.ServeHTTP(w, r)
		}))
		defer provider.Close()
		sb.UseOmpProvider(provider.URL)
		sb.UseRelay(RelayOptions{Start: true})
		sb.writeAbs(filepath.Join(sb.Home, ".omp", "agent", "extensions", "observe-turn.ts"), `import { writeFileSync } from "node:fs"
export default function (omp) {
  omp.on("before_agent_start", event => {
    if (event.prompt === "terma coach on") writeFileSync(process.env.OMP_TEST_DIR + "/command-turn", "")
  })
  omp.on("agent_end", (_, ctx) => {
    writeFileSync(process.env.OMP_TEST_DIR + "/" + ctx.agent.kind, ctx.sessionManager.getSessionId())
  })
}`)
		env := append(sb.termaEnv(), "OMP_SKIP_SETUP=1", "OMP_TEST_DIR="+sb.Dir)
		term, err := Start(sb.Repo, env, 36, 140, b.Path, "--model", "fake/m")
		if err != nil {
			t.Fatal(err)
		}
		defer term.Close("", 0)
		if _, err := term.Expect(regexp.MustCompile("π *>"), 30*time.Second); err != nil {
			t.Fatalf("OMP prompt: %v\n%s", err, term.Screen())
		}
		if err := term.Type("terma coach on"); err != nil {
			t.Fatal(err)
		}
		if !waitUntil(10*time.Second, func() bool {
			return fileExists(filepath.Join(sb.TermaConfig, "notifications", "enabled"))
		}) {
			t.Fatalf("command did not enable notifications\n%s", term.Screen())
		}
		if err := term.Type("OMP_CONTROL_PROMPT"); err != nil {
			t.Fatal(err)
		}
		if !waitUntil(15*time.Second, control.Load) {
			t.Fatalf("ordinary prompt did not reach the provider\n%s", term.Screen())
		}
		if leaked.Load() {
			t.Fatal("terma coach on reached the model provider")
		}
		subscription := func(kind string) string {
			t.Helper()
			path := filepath.Join(sb.Dir, kind)
			var id []byte
			if !waitUntil(15*time.Second, func() bool {
				id, _ = os.ReadFile(path)
				return len(id) > 0
			}) {
				t.Fatalf("missing %s turn\n%s", kind, term.Screen())
			}
			return filepath.Join(sb.TermaConfig, "notifications", "omp~"+string(id)+".sub.json")
		}
		if fileExists(subscription("main")) {
			t.Fatal("ordinary prompt subscribed to server notifications, which this build keeps off")
		}
		if fileExists(filepath.Join(sb.Dir, "command-turn")) {
			t.Fatal("terma coach on started an agent turn")
		}
		if err := term.Type("/tan OMP_TANGENT_PROMPT"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(subscription("sub")); !os.IsNotExist(err) {
			t.Fatalf("expected no subscription for a /tan clone, got %v", err)
		}
	})
}

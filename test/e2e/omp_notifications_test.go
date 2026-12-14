package e2e

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"
)

func TestOmpNotificationCommandStaysLocal(t *testing.T) {
	forEachOmp(t, func(t *testing.T, b Binary) {
		sb := New(t, Isolated)
		sb.RelayAgents = []string{"omp"}
		var leaked, control atomic.Bool
		reply := openAIChatProvider(new(atomic.Int32))
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			if bytes.Contains(body, []byte("terma on")) {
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
		env := append(sb.termaEnv(), "OMP_SKIP_SETUP=1")
		term, err := Start(sb.Repo, env, 36, 140, b.Path, "--model", "fake/m")
		if err != nil {
			t.Fatal(err)
		}
		defer term.Close("", 0)
		if _, err := term.Expect(regexp.MustCompile("π *>"), 30*time.Second); err != nil {
			t.Fatalf("OMP prompt: %v\n%s", err, term.Screen())
		}
		if err := term.Type("terma on"); err != nil {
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
			t.Fatal("terma on reached the model provider")
		}
	})
}

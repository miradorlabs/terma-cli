package e2e

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPostSlackOffline(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, string(body))
		if strings.Contains(string(body), "refused") {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	post := func(news string, env ...string) (string, error) {
		t.Helper()
		got = nil
		path := filepath.Join(dir, "news.json")
		if err := os.WriteFile(path, []byte(news), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "reference/post-slack.sh", path)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	hook := "SLACK_WEBHOOK_URL=" + srv.URL
	const one = `[{"slack":{"text":"one","blocks":[{"text":{"text":"it's $new\nmodel"}},{"type":"actions"}]}}]`

	if out, err := post(one, hook); err != nil || len(got) != 1 || !strings.Contains(got[0], `it's $new\nmodel`) {
		t.Errorf("posted %q: %v %s", got, err, out)
	}
	if out, err := post(one, hook, "DRY_RUN=true"); err != nil || len(got) != 0 || !strings.Contains(out, "it's $new\nmodel") {
		t.Errorf("a dry run posted %q: %v %s", got, err, out)
	}
	if out, err := post(one); err != nil || !strings.Contains(out, "::notice::") {
		t.Errorf("without a webhook: %v %s", err, out)
	}
	if out, err := post(`[]`, hook); err != nil || len(got) != 0 {
		t.Errorf("nothing to say posted %q: %v %s", got, err, out)
	}
	if out, err := post(`[{"slack":{"text":"refused"}},{"slack":{"text":"two"}}]`, hook); err == nil || len(got) != 2 {
		t.Errorf("a refused message stopped the rest or passed: %q %v %s", got, err, out)
	}
}

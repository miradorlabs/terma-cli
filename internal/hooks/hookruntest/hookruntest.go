package hookruntest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func InitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "core.hooksPath", t.TempDir()},
		{"config", "user.email", "dev@example.com"},
		{"config", "user.name", "Dev"},
		{"config", "commit.gpgsign", "false"},
		{"remote", "add", "origin", "https://github.com/acme/" + filepath.Base(dir) + ".git"},
	} {
		if _, err := gitx.Git(context.Background(), dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	resolved, _ := filepath.EvalSymlinks(dir)
	return resolved
}

func CheckoutID(root string) string {
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:])[:32]
}

func WriteFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func ReadFile(t *testing.T, root, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return ""
	}
	return string(data)
}

var spooledAsOf = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

func Spooled(t *testing.T, sp *spool.Spool) []spool.Event {
	t.Helper()
	var out []spool.Event
	res := sp.Flush(context.Background(), spool.SenderFunc(func(_ context.Context, events []spool.Event) ([]spool.Event, error) {
		out = append(out, events...)
		return nil, nil
	}), spool.FlushOptions{Force: true, Now: spooledAsOf})
	if res.Err != nil {
		t.Fatalf("flush: %v", res.Err)
	}
	return out
}

const ProjectID = "project-a"

func Admitting(root string) config.Policy {
	p := config.DefaultPolicy()
	p.Repositories = []string{"github.com/acme/" + filepath.Base(root)}
	return p
}

func Project(t *testing.T) (root, stateDir string, sp *spool.Spool) {
	t.Helper()
	root = InitRepo(t)
	sp, err := OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root, t.TempDir(), sp
}

func Named(events []spool.Event, name string) []spool.Event {
	var out []spool.Event
	for _, e := range events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

func Num(v any) float64 {
	f, _ := v.(float64)
	return f
}

func Joined(v any) string {
	list, _ := v.([]any)
	parts := make([]string, 0, len(list))
	for _, p := range list {
		parts = append(parts, fmt.Sprint(p))
	}
	return strings.Join(parts, ",")
}

func Names(events []spool.Event) string {
	var n []string
	for _, e := range events {
		n = append(n, e.Name)
	}
	return strings.Join(n, " ")
}

func Lifecycle(events []spool.Event) []spool.Event {
	var out []spool.Event
	for _, e := range events {
		switch e.Name {
		case semconv.TermaSessionAccountEvent, semconv.TermaSessionQuotaEvent, semconv.TermaSessionObservationEvent, semconv.TermaSessionCaptureEvent:
			continue
		}
		out = append(out, e)
	}
	return out
}

func Store(t *testing.T, root string) *session.Store {
	t.Helper()
	return session.Open(filepath.Join(root, ".git", project.GitStoreDir))
}

func RelayOn(t *testing.T, stateDir string) {
	t.Helper()
	path := claim.TokenPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("local"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func InJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

const Account = "0123456789abcdef"

func OpenSpool(dir string) (*spool.Spool, error) {
	sp, err := spool.Open(dir)
	if err == nil {
		sp.Bind(Account)
	}
	return sp, err
}

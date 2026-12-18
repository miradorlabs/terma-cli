package cli

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func opencodeSecrets() []string { return []string{opencodeSecretA, opencodeSecretB} }

func opencodeSessions(t *testing.T, dataDir, repoA, repoB string, old time.Time) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Join(dataDir, "opencode.db")), "/")}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	at := old.UnixMilli()
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	run(`CREATE TABLE session (id text PRIMARY KEY, project_id text NOT NULL, parent_id text, slug text NOT NULL, directory text NOT NULL, title text NOT NULL, version text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL);
CREATE TABLE message (id text PRIMARY KEY, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);
CREATE TABLE part (id text PRIMARY KEY, message_id text NOT NULL, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);`)
	for i, s := range []struct{ id, repo, secret string }{{"ses_oc_a", repoA, opencodeSecretA}, {"ses_oc_b", repoB, opencodeSecretB}} {
		msg, _ := json.Marshal(map[string]any{"role": "user", "time": map[string]any{"created": at}})
		part, _ := json.Marshal(map[string]any{"type": "text", "text": s.secret})
		run(`INSERT INTO session VALUES (?, 'p', NULL, 's', ?, 'Title', '1.19.6', ?, ?)`, s.id, s.repo, at, at)
		run(`INSERT INTO message VALUES (?, ?, ?, ?, ?)`, s.id+"-u", s.id, at+int64(i), at+int64(i), string(msg))
		run(`INSERT INTO part VALUES (?, ?, ?, ?, ?, ?)`, s.id+"-p", s.id+"-u", s.id, at+int64(i), at+int64(i), string(part))
	}
}

package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type ProviderRequest struct {
	Probe  string              `json:"probe,omitempty"`
	Host   string              `json:"host,omitempty"`
	Method string              `json:"method"`
	Path   string              `json:"path"`
	Query  string              `json:"query,omitempty"`
	Header map[string][]string `json:"header,omitempty"`
	Body   json.RawMessage     `json:"body,omitempty"`
	Text   string              `json:"text,omitempty"`
	Status int                 `json:"status,omitempty"`
	At     time.Time           `json:"at"`
	When   string              `json:"when,omitempty"`
	Error  string              `json:"error,omitempty"`
}

type Profile struct {
	Harness      string `json:"harness"`
	Version      string `json:"version"`
	Scenario     string `json:"scenario"`
	Platform     string `json:"platform"`
	Failed       bool   `json:"failed,omitempty"`
	unpublished  bool
	Command      []string                   `json:"command,omitempty"`
	Requests     []ProviderRequest          `json:"requests"`
	Help         map[string]string          `json:"help,omitempty"`
	Placeholders map[string]string          `json:"placeholders,omitempty"`
	Probes       map[string]json.RawMessage `json:"probes,omitempty"`
	Egress       []ProviderRequest          `json:"egress,omitempty"`
	Files        map[string]json.RawMessage `json:"files,omitempty"`
	Binary       json.RawMessage            `json:"binary,omitempty"`
	Notes        []string                   `json:"notes,omitempty"`
	At           time.Time                  `json:"at"`
}

const maxProfileBody = 16 << 20

var credentialHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "x-api-key": true, "x-goog-api-key": true,
	"api-key": true, "cookie": true, "chatgpt-account-id": true, "openai-organization": true,
	"openai-project": true,
}

type profileID struct{ harness, version, scenario string }

var (
	profilesMu sync.Mutex
	profiles   = map[profileID]*Profile{}
)

func profileOf(t *testing.T, b Binary) *Profile {
	t.Helper()
	scenario, _, _ := strings.Cut(t.Name(), "/")
	id := profileID{b.Harness, b.Version, scenario}
	unpublished := harnessOf(t) == ""
	profilesMu.Lock()
	defer profilesMu.Unlock()
	if p := profiles[id]; p != nil {
		return p
	}
	p := &Profile{Harness: b.Harness, Version: b.Version, Scenario: scenario, Platform: runtime.GOOS + "/" + runtime.GOARCH,
		Requests: []ProviderRequest{}, At: time.Now().UTC(), unpublished: unpublished}
	profiles[id] = p
	t.Cleanup(func() {
		profilesMu.Lock()
		defer profilesMu.Unlock()
		p.Failed = p.Failed || t.Failed()
	})
	return p
}

var captureScenarioName = regexp.MustCompile(`^Test[A-Za-z0-9]*?(Profile|Probe)`)

func scenarioOfBuild(t *testing.T, b Binary) {
	t.Helper()
	scenarioOf(t, b.Harness)
	if scenario, _, _ := strings.Cut(t.Name(), "/"); captureScenarioName.MatchString(scenario) {
		t.Cleanup(func() {
			if t.Failed() {
				failedCapture(t, b)
			}
		})
	}
}

func failedCapture(t *testing.T, b Binary) *Profile {
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	p.Failed = true
	return p
}

func CaptureProvider(t *testing.T, b Binary, next http.Handler) http.Handler {
	t.Helper()
	return CaptureProbe(t, b, "first-turn", next)
}

func CaptureProbe(t *testing.T, b Binary, probe string, next http.Handler) http.Handler {
	t.Helper()
	p := profileOf(t, b)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(io.LimitReader(r.Body, maxProfileBody))
		if err != nil {
			t.Errorf("read the provider request: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		req := ProviderRequest{Probe: probe, At: time.Now().UTC(), Method: r.Method, Path: r.URL.Path, Query: RedactQuery(r.URL.RawQuery), Header: RedactHeader(r.Header)}
		req.Body, req.Text = profileBody(r.Header.Get("Content-Encoding"), data)
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		req.Status = sw.status
		profilesMu.Lock()
		p.Requests = append(p.Requests, req)
		profilesMu.Unlock()
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func Placeholder(t *testing.T, b Binary, literal, name string) {
	t.Helper()
	if literal == "" {
		return
	}
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	if p.Placeholders == nil {
		p.Placeholders = map[string]string{}
	}
	p.Placeholders[literal] = name
}

func PlaceSandbox(t *testing.T, b Binary, sb *Sandbox) {
	t.Helper()
	for literal, name := range map[string]string{sb.Repo: "<repo>", sb.Home: "<home>", sb.Dir: "<sandbox>",
		sb.TermaConfig: "<terma-config>", sb.ClaudeConfig: "<claude-config>", sb.CodexHome: "<codex-home>", sb.WorkDir: "<workdir>"} {
		Placeholder(t, b, literal, name)
	}
	if root := npmPackageRoot(b.Path); root != "" {
		Placeholder(t, b, root, "<install>")
	}
}

func npmPackageRoot(path string) string {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	for dir := filepath.Dir(real); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		parent := filepath.Dir(dir)
		if filepath.Base(parent) == "node_modules" ||
			strings.HasPrefix(filepath.Base(parent), "@") && filepath.Base(filepath.Dir(parent)) == "node_modules" {
			if fileExists(filepath.Join(dir, "package.json")) {
				return dir
			}
		}
	}
	return ""
}

func RecordProbe(t *testing.T, b Binary, name string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Errorf("probe %s: %v", name, err)
		return
	}
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	if p.Probes == nil {
		p.Probes = map[string]json.RawMessage{}
	}
	p.Probes[name] = data
}

func RecordFile(t *testing.T, b Binary, kind string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Errorf("file %s: %v", kind, err)
		return
	}
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	if p.Files == nil {
		p.Files = map[string]json.RawMessage{}
	}
	p.Files[kind] = data
}

func RecordBinary(t *testing.T, b Binary, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Errorf("binary facts: %v", err)
		return
	}
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	p.Binary = data
}

func RecordNote(t *testing.T, b Binary, note string) {
	t.Helper()
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	if !slices.Contains(p.Notes, note) {
		p.Notes = append(p.Notes, note)
	}
}

func RecordEgress(t *testing.T, b Binary, req ProviderRequest) {
	t.Helper()
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	p.Egress = append(p.Egress, req)
}

func RedactHeader(h http.Header) map[string][]string {
	out := map[string][]string{}
	for name, values := range h {
		if credentialHeaders[strings.ToLower(name)] {
			values = []string{"[redacted]"}
		}
		out[strings.ToLower(name)] = values
	}
	return out
}

func RedactQuery(raw string) string {
	if raw == "" {
		return raw
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		k, v, ok := strings.Cut(part, "=")
		if !ok || v == "" {
			continue
		}
		name, err := url.QueryUnescape(k)
		if err != nil {
			name = k
		}
		value, err := url.QueryUnescape(v)
		if err != nil {
			value = v
		}
		if secretName(name) || strings.EqualFold(name, "sig") || secretValueRE.MatchString(value) {
			parts[i] = k + "=[redacted]"
		}
	}
	return strings.Join(parts, "&")
}

func ProfileBody(encoding string, data []byte) (json.RawMessage, string) {
	return profileBody(encoding, data)
}

func profileBody(encoding string, data []byte) (json.RawMessage, string) {
	if strings.EqualFold(encoding, "gzip") {
		if zr, err := gzip.NewReader(bytes.NewReader(data)); err == nil {
			if plain, err := io.ReadAll(io.LimitReader(zr, maxProfileBody)); err == nil {
				data = plain
			}
		}
	}
	switch {
	case len(data) == 0:
		return nil, ""
	case json.Valid(data):
		return json.RawMessage(data), ""
	case utf8.Valid(data):
		return nil, string(data)
	}
	return nil, "base64:" + base64.StdEncoding.EncodeToString(data)
}

func RecordHelp(t *testing.T, b Binary, env []string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.Path, args...)
	cmd.Env = append(env, "NO_COLOR=1", "TERM=dumb")
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		t.Logf("%s %s: %v", b.Harness, strings.Join(args, " "), err)
		text += "\n[" + err.Error() + "]"
	}
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	if p.Help == nil {
		p.Help = map[string]string{}
	}
	p.Help[strings.Join(args, " ")] = text
}

func RecordCommand(t *testing.T, b Binary, args []string) {
	t.Helper()
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	p.Command = append([]string{b.Harness}, args...)
}

func WriteProfiles(dir string) error {
	path := filepath.Join(dir, "profiles.json")
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	profilesMu.Lock()
	rows := make([]Profile, 0, len(profiles))
	for _, p := range profiles {
		if !p.unpublished {
			rows = append(rows, *p)
		}
	}
	profilesMu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		return a.Harness+"\x00"+a.Version+"\x00"+a.Scenario < b.Harness+"\x00"+b.Version+"\x00"+b.Scenario
	})
	var buf bytes.Buffer
	buf.WriteString("[\n")
	for i, p := range rows {
		line, err := json.Marshal(p)
		if err != nil {
			return err
		}
		buf.Write(line)
		if i < len(rows)-1 {
			buf.WriteByte(',')
		}
		buf.WriteByte('\n')
	}
	buf.WriteString("]\n")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

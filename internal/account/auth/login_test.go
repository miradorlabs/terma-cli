package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type recordingExchanger struct {
	code      string
	verifier  string
	port      int
	delegated bool
	err       error
}

func (r *recordingExchanger) ExchangeCode(_ context.Context, code, verifier string, port int) (*Credential, error) {
	r.code, r.verifier, r.port = code, verifier, port
	if r.err != nil {
		return nil, r.err
	}
	return &Credential{AccessToken: "mir_cli_test", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (r *recordingExchanger) ExchangeDelegatedCode(ctx context.Context, code, verifier string) (*Credential, error) {
	r.delegated = true
	return r.ExchangeCode(ctx, code, verifier, 0)
}

func browser(t *testing.T, authURL string, code string, overrideState string) {
	t.Helper()
	port, state := portFrom(t, authURL)
	if overrideState != "" {
		state = overrideState
	}

	callback := fmt.Sprintf("http://127.0.0.1:%d/callback?code=%s&state=%s", port, url.QueryEscape(code), url.QueryEscape(state))
	resp, err := http.Get(callback)
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
}

func postBrowser(t *testing.T, authURL string, code string, overrideState string) int {
	t.Helper()
	port, state := portFrom(t, authURL)
	if overrideState != "" {
		state = overrideState
	}
	form := url.Values{"code": {code}, "state": {state}}
	resp, err := http.PostForm(fmt.Sprintf("http://127.0.0.1:%d/callback", port), form)
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func startLogin(t *testing.T, exchanger TokenExchanger) (authURL string, done <-chan error) {
	t.Helper()
	capture := &urlCapture{ch: make(chan string, 1)}
	errs := make(chan error, 1)
	go func() {
		_, err := Login(context.Background(), exchanger, LoginOptions{
			AppURL: "https://app.example.test", NoBrowser: true, Out: capture,
		})
		errs <- err
	}()
	return <-capture.ch, errs
}

type urlCapture struct {
	ch   chan string
	seen bool
	buf  strings.Builder
}

func (c *urlCapture) Write(p []byte) (int, error) {
	c.buf.Write(p)
	if !c.seen {
		if u := extractURL(c.buf.String()); u != "" {
			c.seen = true
			c.ch <- u
		}
	}
	return len(p), nil
}

func extractURL(s string) string {
	i := strings.Index(s, "http://")
	if i < 0 {
		i = strings.Index(s, "https://")
	}
	if i < 0 {
		return ""
	}
	rest := s[i:]
	end := strings.IndexAny(rest, " \n\t")
	if end < 0 {
		return ""
	}
	return rest[:end]
}

func TestLogin_ExchangesCodeWithTheVerifierAndPort(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	capture := &urlCapture{ch: make(chan string, 1)}

	done := make(chan error, 1)
	var cred *Credential
	go func() {
		var err error
		cred, err = Login(context.Background(), exchanger, LoginOptions{
			AppURL:    "https://app.example.test",
			Label:     "test-host",
			NoBrowser: true,
			Out:       capture,
		})
		done <- err
	}()

	authURL := <-capture.ch
	browser(t, authURL, "mir_cod_abc123", "")

	if err := <-done; err != nil {
		t.Fatalf("Login: %v", err)
	}
	if cred == nil || cred.AccessToken != "mir_cli_test" {
		t.Fatalf("expected the exchanged credential, got %+v", cred)
	}
	if exchanger.code != "mir_cod_abc123" {
		t.Errorf("code = %q, want the one delivered to the callback", exchanger.code)
	}

	parsed, _ := url.Parse(authURL)
	challenge := parsed.Query().Get("challenge")
	sum := sha256.Sum256([]byte(exchanger.verifier))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); challenge != want {
		t.Errorf("challenge %q is not the S256 hash of the verifier sent to the token endpoint", challenge)
	}
	if strings.Contains(authURL, exchanger.verifier) {
		t.Error("the PKCE verifier leaked into the browser URL")
	}

	if mode := parsed.Query().Get("response_mode"); mode != "form_post" {
		t.Errorf("response_mode = %q, want form_post: the page posts the code only to a CLI that says it takes a POST", mode)
	}
	if protocol := parsed.Query().Get("protocol"); protocol != "user" {
		t.Errorf("protocol = %q, want user: the approval is for one user session", protocol)
	}
	if parsed.Query().Has("org") {
		t.Error("the link names an organization: a user session covers every one the person belongs to")
	}

	wantPort, _ := strconv.Atoi(parsed.Query().Get("port"))
	if exchanger.port != wantPort {
		t.Errorf("exchanged port = %d, advertised %d", exchanger.port, wantPort)
	}
}

func TestLogin_PropagatesExchangeFailure(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("invalid or expired credentials")
	exchanger := &recordingExchanger{err: wantErr}
	capture := &urlCapture{ch: make(chan string, 1)}

	done := make(chan error, 1)
	go func() {
		_, err := Login(context.Background(), exchanger, LoginOptions{
			AppURL:    "https://app.example.test",
			NoBrowser: true,
			Out:       capture,
		})
		done <- err
	}()

	browser(t, <-capture.ch, "mir_cod_expired", "")

	if err := <-done; !errors.Is(err, wantErr) {
		t.Fatalf("expected the exchange error to surface, got %v", err)
	}
}

func TestCredentialExpired(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cred Credential
		want bool
	}{
		{"zero expiry is treated as expired", Credential{}, true},
		{"past expiry", Credential{ExpiresAt: time.Now().Add(-time.Minute)}, true},
		{"expiring within the skew", Credential{ExpiresAt: time.Now().Add(30 * time.Second)}, true},
		{"comfortably live", Credential{ExpiresAt: time.Now().Add(time.Hour)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cred.Expired(); got != tc.want {
				t.Errorf("Expired() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNewPKCE_ProducesAValidS256Pair(t *testing.T) {
	t.Parallel()
	pkce, err := NewPKCE()
	if err != nil {
		t.Fatalf("NewPKCE: %v", err)
	}
	if len(pkce.Verifier) < 43 || len(pkce.Verifier) > 128 {
		t.Errorf("verifier length %d is outside the RFC 7636 range", len(pkce.Verifier))
	}
	if len(pkce.Challenge) != 43 {
		t.Errorf("challenge length = %d, want 43", len(pkce.Challenge))
	}

	other, err := NewPKCE()
	if err != nil {
		t.Fatalf("NewPKCE: %v", err)
	}
	if other.Verifier == pkce.Verifier {
		t.Error("two logins produced the same verifier")
	}
}

func callbackWithHost(t *testing.T, port int, host, code, state string) *http.Response {
	t.Helper()
	target := fmt.Sprintf("http://127.0.0.1:%d/callback?code=%s&state=%s",
		port, url.QueryEscape(code), url.QueryEscape(state))
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	return resp
}

func portFrom(t *testing.T, authURL string) (port int, state string) {
	t.Helper()
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("parse authorize url: %v", err)
	}
	p, err := strconv.Atoi(parsed.Query().Get("port"))
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}
	return p, parsed.Query().Get("state")
}

func TestLogin_RejectsCallbackFromAForeignHost(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	capture := &urlCapture{ch: make(chan string, 1)}

	done := make(chan error, 1)
	go func() {
		_, err := Login(context.Background(), exchanger, LoginOptions{
			AppURL: "https://app.example.test", NoBrowser: true, Out: capture,
		})
		done <- err
	}()

	authURL := <-capture.ch
	port, state := portFrom(t, authURL)

	resp := callbackWithHost(t, port, "evil.example.com:"+strconv.Itoa(port), "mir_cod_rebind", state)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("foreign Host should be rejected, got %d", resp.StatusCode)
	}
	if exchanger.code != "" {
		t.Error("a code delivered under a foreign Host must never be exchanged")
	}

	browser(t, authURL, "mir_cod_real", "")
	if err := <-done; err != nil {
		t.Fatalf("Login: %v", err)
	}
	if exchanger.code != "mir_cod_real" {
		t.Errorf("code = %q, want the legitimate one", exchanger.code)
	}
}

func TestLogin_WrongStateDoesNotCancelThePendingLogin(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	capture := &urlCapture{ch: make(chan string, 1)}

	done := make(chan error, 1)
	go func() {
		_, err := Login(context.Background(), exchanger, LoginOptions{
			AppURL: "https://app.example.test", NoBrowser: true, Out: capture,
		})
		done <- err
	}()

	authURL := <-capture.ch

	for i := range 3 {
		browser(t, authURL, fmt.Sprintf("mir_cod_attacker%d", i), "not-the-state-we-issued")
	}
	browser(t, authURL, "mir_cod_real", "")

	if err := <-done; err != nil {
		t.Fatalf("Login should survive hostile callbacks: %v", err)
	}
	if exchanger.code != "mir_cod_real" {
		t.Errorf("code = %q, want the legitimate one — an attacker must not be able to divert or cancel the login", exchanger.code)
	}
}

func TestLogin_HostileCallbacksAloneNeverAuthenticate(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	capture := &urlCapture{ch: make(chan string, 1)}

	done := make(chan error, 1)
	go func() {
		_, err := Login(context.Background(), exchanger, LoginOptions{
			AppURL:    "https://app.example.test",
			NoBrowser: true,
			Out:       capture,
			Timeout:   2 * time.Second,
		})
		done <- err
	}()

	authURL := <-capture.ch
	browser(t, authURL, "mir_cod_attacker", "not-the-state-we-issued")

	err := <-done
	if err == nil {
		t.Fatal("expected the login to fail when only hostile callbacks arrive")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("expected a timeout, got %v", err)
	}
	if exchanger.code != "" {
		t.Error("a code with the wrong state must never reach the token endpoint")
	}
}

func TestLogin_AcceptsAPostedCallback(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	authURL, done := startLogin(t, exchanger)

	if status := postBrowser(t, authURL, "mir_cod_posted", ""); status != http.StatusOK {
		t.Errorf("posted callback status = %d, want 200", status)
	}
	if err := <-done; err != nil {
		t.Fatalf("Login: %v", err)
	}
	if exchanger.code != "mir_cod_posted" {
		t.Errorf("code = %q, want the posted one", exchanger.code)
	}
	if want, _ := portFrom(t, authURL); exchanger.port != want {
		t.Errorf("exchanged port = %d, advertised %d", exchanger.port, want)
	}
}

func TestLogin_PostReadsOnlyItsBody(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	authURL, done := startLogin(t, exchanger)
	port, state := portFrom(t, authURL)

	base := fmt.Sprintf("http://127.0.0.1:%d/callback", port)
	for _, tc := range []struct {
		name  string
		query string
		body  url.Values
	}{
		{"code and state in the query", "?code=mir_cod_query&state=" + url.QueryEscape(state), url.Values{}},
		{"state in the body, code in the query", "?code=mir_cod_query", url.Values{"state": {state}}},
	} {
		resp, err := http.PostForm(base+tc.query, tc.body)
		if err != nil {
			t.Fatalf("%s: callback request: %v", tc.name, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: a POST must be read from its body only, got %d", tc.name, resp.StatusCode)
		}
	}

	resp, err := http.PostForm(base+"?code=mir_cod_query&state=not-the-state-we-issued",
		url.Values{"code": {"mir_cod_real"}, "state": {state}})
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("a POST whose body is right should be accepted whatever its query says, got %d", resp.StatusCode)
	}
	if err := <-done; err != nil {
		t.Fatalf("Login: %v", err)
	}
	if exchanger.code != "mir_cod_real" {
		t.Errorf("code = %q, want the one in the posted body", exchanger.code)
	}
}

func TestLogin_RejectsAPostedCallbackFromAForeignHost(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	authURL, done := startLogin(t, exchanger)
	port, state := portFrom(t, authURL)

	form := url.Values{"code": {"mir_cod_rebind"}, "state": {state}}
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/callback", port), strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = "evil.example.com:" + strconv.Itoa(port)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("callback request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("foreign Host should be rejected, got %d", resp.StatusCode)
	}

	postBrowser(t, authURL, "mir_cod_real", "")
	if err := <-done; err != nil {
		t.Fatalf("Login: %v", err)
	}
	if exchanger.code != "mir_cod_real" {
		t.Errorf("code = %q, want the legitimate one", exchanger.code)
	}
}

func TestLogin_RefusedCallbacksDoNotCancelThePendingLogin(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	authURL, done := startLogin(t, exchanger)
	port, state := portFrom(t, authURL)
	callback := fmt.Sprintf("http://127.0.0.1:%d/callback", port)

	if status := postBrowser(t, authURL, "mir_cod_attacker", "not-the-state-we-issued"); status != http.StatusBadRequest {
		t.Errorf("wrong state: status = %d, want 400", status)
	}

	big := url.Values{"code": {strings.Repeat("a", maxCallbackBody)}, "state": {state}}
	resp, err := http.PostForm(callback, big)
	if err != nil {
		t.Fatalf("oversized callback: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("oversized body: status = %d, want 400", resp.StatusCode)
	}

	for _, method := range []string{http.MethodPut, http.MethodHead, http.MethodDelete} {
		req, err := http.NewRequest(method, callback+"?code=mir_cod_other&state="+url.QueryEscape(state), nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s callback: %v", method, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", method, resp.StatusCode)
		}
		if allow := resp.Header.Get("Allow"); allow != "GET, POST" {
			t.Errorf("%s: Allow = %q, want \"GET, POST\"", method, allow)
		}
	}

	postBrowser(t, authURL, "mir_cod_real", "")
	if err := <-done; err != nil {
		t.Fatalf("Login should survive refused callbacks: %v", err)
	}
	if exchanger.code != "mir_cod_real" {
		t.Errorf("code = %q, want the legitimate one", exchanger.code)
	}
}

func pasteLogin(t *testing.T, exchanger TokenExchanger, pasted string) (*Credential, string, error) {
	t.Helper()
	var out strings.Builder
	cred, err := Login(context.Background(), exchanger, LoginOptions{
		AppURL: "https://app.example.test", CodeIn: strings.NewReader(pasted), Out: &out, Timeout: 10 * time.Second,
	})
	return cred, out.String(), err
}

func TestLogin_ExchangesAPastedCodeWithTheVerifierAndPort(t *testing.T) {
	t.Parallel()
	exchanger := &recordingExchanger{}
	cred, out, err := pasteLogin(t, exchanger, "  mir_cod_pasted \r\nnext prompt's answer\n")
	if err != nil || cred == nil || cred.AccessToken != "mir_cli_test" {
		t.Fatalf("Login = %+v, %v\n%s", cred, err, out)
	}
	if exchanger.code != "mir_cod_pasted" || exchanger.delegated {
		t.Errorf("exchanged %q (delegated %v), want the trimmed pasted code as a loopback login", exchanger.code, exchanger.delegated)
	}
	query := func() url.Values { u, _ := url.Parse(extractURL(out)); return u.Query() }()
	if got := query.Get("response_mode"); got != "code" {
		t.Errorf("response_mode = %q, want code so the page shows the code instead of posting it", got)
	}
	sum := sha256.Sum256([]byte(exchanger.verifier))
	if query.Get("challenge") != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Error("the exchanged verifier does not match the challenge in the URL")
	}
	if query.Get("port") != strconv.Itoa(exchanger.port) || exchanger.port < 1024 {
		t.Errorf("exchanged port %d, URL port %q: the code is bound to the port in the URL", exchanger.port, query.Get("port"))
	}
}

func TestLogin_NoPastedCodeNeverExchanges(t *testing.T) {
	t.Parallel()
	for _, pasted := range []string{"", "\n", "   \n"} {
		exchanger := &recordingExchanger{}
		if _, out, err := pasteLogin(t, exchanger, pasted); err == nil || exchanger.verifier != "" {
			t.Errorf("pasted %q: err = %v, exchanged = %v; want an error and no exchange\n%s", pasted, err, exchanger.verifier != "", out)
		}
	}
}

func TestLogin_WaitingForAPastedCodeTimesOut(t *testing.T) {
	t.Parallel()
	in, feed := io.Pipe()
	defer func() { _ = feed.Close() }()
	exchanger := &recordingExchanger{}
	_, err := Login(context.Background(), exchanger, LoginOptions{
		AppURL: "https://app.example.test", CodeIn: in, Out: io.Discard, Timeout: 20 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") || exchanger.verifier != "" {
		t.Fatalf("err = %v, exchanged = %v; want a timeout and no exchange", err, exchanger.verifier != "")
	}
}

type refusedCode struct{}

func (refusedCode) Error() string         { return "invalid or expired credentials" }
func (refusedCode) Unauthenticated() bool { return true }

type typoExchanger struct {
	recordingExchanger
	right string
	tried []string
}

func (e *typoExchanger) ExchangeCode(ctx context.Context, code, verifier string, port int) (*Credential, error) {
	e.tried = append(e.tried, code)
	if code != e.right {
		return nil, fmt.Errorf("exchange: %w", refusedCode{})
	}
	return e.recordingExchanger.ExchangeCode(ctx, code, verifier, port)
}

func TestLogin_ARefusedPastedCodeIsAskedForAgain(t *testing.T) {
	t.Parallel()
	exchanger := &typoExchanger{right: "K7M2XQ"}
	cred, out, err := pasteLogin(t, exchanger, "K7M2XO\nK7M2XQ\n")
	if err != nil || cred == nil {
		t.Fatalf("Login = %+v, %v\n%s", cred, err, out)
	}
	if !slices.Equal(exchanger.tried, []string{"K7M2XO", "K7M2XQ"}) {
		t.Errorf("tried %q, want the mistyped code then the right one", exchanger.tried)
	}
	if !strings.Contains(out, "15 minutes") || !strings.Contains(out, "That code was not accepted") {
		t.Errorf("output should give the code's lifetime and ask again after a refusal:\n%s", out)
	}
}

func TestLogin_PastedCodeStopsAfterFiveRefusals(t *testing.T) {
	t.Parallel()
	exchanger := &typoExchanger{right: "K7M2XQ"}
	_, out, err := pasteLogin(t, exchanger, strings.Repeat("K7M2XO\n", 8))
	if _, refused := errors.AsType[refusedCode](err); !refused || !strings.Contains(err.Error(), "run the command again") {
		t.Fatalf("err = %v, want the refusal and a pointer to start over\n%s", err, out)
	}
	if len(exchanger.tried) != pastedCodeAttempts {
		t.Errorf("tried %d codes, want %d: the code is spent after that many", len(exchanger.tried), pastedCodeAttempts)
	}
}

func TestLogin_ARefusedPastedCodeWithNoMoreInputReportsTheRefusal(t *testing.T) {
	t.Parallel()
	exchanger := &typoExchanger{right: "K7M2XQ"}
	_, _, err := pasteLogin(t, exchanger, "K7M2XO\n")
	if _, refused := errors.AsType[refusedCode](err); !refused || len(exchanger.tried) != 1 {
		t.Fatalf("err = %v after %d exchanges, want the gateway's refusal after one", err, len(exchanger.tried))
	}
}

func TestLogin_AFailedExchangeThatIsNotARefusalIsNotRetried(t *testing.T) {
	t.Parallel()
	down := errors.New("dial tcp: connection refused")
	_, out, err := pasteLogin(t, &recordingExchanger{err: down}, "K7M2XQ\nK7M2XQ\n")
	if !errors.Is(err, down) || strings.Contains(out, "not accepted") {
		t.Fatalf("err = %v, want the transport failure as is\n%s", err, out)
	}
}

func TestOpenBrowserIsDisabledInTests(t *testing.T) {
	if runtime.GOOS != "windows" {
		binDir := t.TempDir()
		marker := filepath.Join(binDir, "launched")
		script := "#!/bin/sh\necho \"$*\" > " + marker + "\n"
		for _, name := range []string{"open", "xdg-open"} {
			if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if err := openBrowser("https://example.invalid/cli/auth"); err == nil {
			t.Fatal("openBrowser succeeded during go test; tests must never launch a browser")
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("openBrowser executed launcher during go test")
		}
		return
	}
	if err := openBrowser("https://example.invalid/cli/auth"); err == nil {
		t.Fatal("openBrowser succeeded during go test; tests must never launch a browser")
	}
}

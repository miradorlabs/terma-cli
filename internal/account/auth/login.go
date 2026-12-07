package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/machine"
)

const loginTimeout = 5 * time.Minute

const (
	pastedCodeExchangeTimeout = 30 * time.Second
	pastedCodeAttempts        = 5
)

const maxCallbackBody = 8 << 10

const userProtocol = "user"

const (
	responseModeFormPost = "form_post"
	responseModeCode     = "code"
)

type TokenExchanger interface {
	ExchangeCode(ctx context.Context, code, verifier string, port int) (*Credential, error)
	ExchangeDelegatedCode(ctx context.Context, code, verifier string) (*Credential, error)
}

type LoginOptions struct {
	AppURL    string
	Label     string
	NoBrowser bool
	CodeIn    io.Reader
	Out       io.Writer
	Timeout   time.Duration
}

func Login(ctx context.Context, exchanger TokenExchanger, opts LoginOptions) (*Credential, error) {
	out := opts.Out
	if out == nil {
		out = os.Stderr
	}

	pkce, err := NewPKCE()
	if err != nil {
		return nil, err
	}
	state, err := newState()
	if err != nil {
		return nil, fmt.Errorf("generate state: %w", err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen on loopback: %w", err)
	}
	defer func() { _ = listener.Close() }()

	port := listener.Addr().(*net.TCPAddr).Port

	timeout := opts.Timeout
	if timeout == 0 {
		timeout = loginTimeout
	}
	if opts.CodeIn != nil {
		authURL := buildAuthorizeURL(opts.AppURL, pkce.Challenge, state, port, opts.Label, responseModeCode)
		return loginWithPastedCode(ctx, exchanger, opts.CodeIn, out, authURL, pkce.Verifier, port, timeout)
	}

	type callback struct {
		code string
		err  error
	}
	results := make(chan callback, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRequest(r, port) {
			http.Error(w, "invalid host", http.StatusBadRequest)
			return
		}

		gotState, code, ok := callbackParams(w, r)
		if !ok {
			return
		}

		if subtle.ConstantTimeCompare([]byte(gotState), []byte(state)) != 1 {
			writeAuthFailed(w, "This request did not match the login your terminal started.")
			return
		}
		if code == "" {
			writeAuthFailed(w, "No authorization code was returned.")
			return
		}
		writeSignedIn(w)
		results <- callback{code: code}
	})

	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			results <- callback{err: fmt.Errorf("loopback server: %w", err)}
		}
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	authURL := buildAuthorizeURL(opts.AppURL, pkce.Challenge, state, port, opts.Label, responseModeFormPost)
	if opts.NoBrowser {
		fmt.Fprintf(out, "Open this URL to authorize the CLI:\n\n  %s\n\n", authURL)
	} else {
		fmt.Fprintf(out, "Opening your browser to authorize the CLI.\nIf it does not open, visit:\n\n  %s\n\n", authURL)
		if err := openBrowser(authURL); err != nil {
			fmt.Fprintf(out, "Could not open a browser automatically (%v). Use the URL above.\n\n", err)
		}
	}
	fmt.Fprintln(out, "Waiting for authorization...")

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case res := <-results:
		if res.err != nil {
			return nil, res.err
		}
		return exchanger.ExchangeCode(ctx, res.code, pkce.Verifier, port)
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("timed out after %s waiting for browser authorization", timeout)
		}
		return nil, ctx.Err()
	}
}

type refusedExchange interface {
	error
	Unauthenticated() bool
}

func loginWithPastedCode(ctx context.Context, exchanger TokenExchanger, in io.Reader, out io.Writer, authURL, verifier string, port int, timeout time.Duration) (*Credential, error) {
	fmt.Fprintf(out, "Open this URL in a browser on any device to authorize the CLI:\n\n  %s\n\n", authURL)
	fmt.Fprint(out, "Enter the code the page shows, then press Enter (it expires 15 minutes after you authorize): ")
	var refusal error
	for attempt := 1; ; attempt++ {
		code, err := readPastedCode(ctx, in, timeout)
		if err != nil && refusal != nil && ctx.Err() == nil {
			return nil, fmt.Errorf("the sign-in code was not accepted: %w", refusal)
		}
		if err != nil {
			return nil, err
		}
		cred, err := exchangePastedCode(ctx, exchanger, code, verifier, port)
		refused, isRefusal := errors.AsType[refusedExchange](err)
		switch {
		case err == nil:
			return cred, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case !isRefusal || !refused.Unauthenticated():
			return nil, err
		case attempt == pastedCodeAttempts:
			return nil, fmt.Errorf("the sign-in code was not accepted %d times, so it no longer works; run the command again for a new one: %w", attempt, err)
		}
		refusal = err
		fmt.Fprint(out, "That code was not accepted. Check it against the page and enter it again: ")
	}
}

func exchangePastedCode(ctx context.Context, exchanger TokenExchanger, code, verifier string, port int) (*Credential, error) {
	ctx, cancel := context.WithTimeout(ctx, pastedCodeExchangeTimeout)
	defer cancel()
	return exchanger.ExchangeCode(ctx, code, verifier, port)
}

func readPastedCode(ctx context.Context, in io.Reader, timeout time.Duration) (string, error) {
	line, err := readGrantLine(ctx, in, timeout)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, errGrantTimeout):
		return "", fmt.Errorf("timed out after %s waiting for the sign-in code", timeout)
	case err != nil && !errors.Is(err, io.EOF):
		return "", fmt.Errorf("read the sign-in code: %w", err)
	}
	code := strings.TrimSpace(string(line))
	if code == "" {
		return "", errors.New("no sign-in code was entered")
	}
	return code, nil
}

func callbackParams(w http.ResponseWriter, r *http.Request) (state, code string, ok bool) {
	switch r.Method {
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, maxCallbackBody)
		if err := r.ParseForm(); err != nil {
			writeAuthFailed(w, "The authorization response could not be read.")
			return "", "", false
		}
		return r.PostForm.Get("state"), r.PostForm.Get("code"), true
	case http.MethodGet:
		query := r.URL.Query()
		return query.Get("state"), query.Get("code"), true
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return "", "", false
	}
}

func isLoopbackRequest(r *http.Request, port int) bool {
	host, hostPort, err := net.SplitHostPort(r.Host)
	if err != nil {
		return false
	}
	if hostPort != strconv.Itoa(port) {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func buildAuthorizeURL(appURL, challenge, state string, port int, label, responseMode string) string {
	u := appURL + "/cli/auth"
	q := url.Values{}
	q.Set("challenge", challenge)
	q.Set("state", state)
	q.Set("port", strconv.Itoa(port))
	q.Set("response_mode", responseMode)
	q.Set("protocol", userProtocol)
	if label != "" {
		q.Set("label", label)
	}
	return u + "?" + q.Encode()
}

func DefaultLabel() string {
	if host := machine.Name(); host != "" {
		return host
	}
	return runtime.GOOS
}

var browserDisabled string

func openBrowser(target string) error {
	if testing.Testing() || browserDisabled != "" {
		return errors.New("browser launch disabled in tests")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", target)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		cmd = exec.Command("xdg-open", target)
	}
	return cmd.Start()
}

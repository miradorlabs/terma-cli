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
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/machine"
)

const loginTimeout = 5 * time.Minute

const maxCallbackBody = 8 << 10

const userProtocol = "user"

type TokenExchanger interface {
	ExchangeCode(ctx context.Context, code, verifier string, port int) (*Credential, error)
	ExchangeDelegatedCode(ctx context.Context, code, verifier string) (*Credential, error)
}

type LoginOptions struct {
	AppURL    string
	Label     string
	NoBrowser bool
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

	authURL := buildAuthorizeURL(opts.AppURL, pkce.Challenge, state, port, opts.Label)
	if opts.NoBrowser {
		fmt.Fprintf(out, "Open this URL to authorize the CLI:\n\n  %s\n\n", authURL)
	} else {
		fmt.Fprintf(out, "Opening your browser to authorize the CLI.\nIf it does not open, visit:\n\n  %s\n\n", authURL)
		if err := openBrowser(authURL); err != nil {
			fmt.Fprintf(out, "Could not open a browser automatically (%v). Use the URL above.\n\n", err)
		}
	}
	fmt.Fprintln(out, "Waiting for authorization...")

	timeout := opts.Timeout
	if timeout == 0 {
		timeout = loginTimeout
	}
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

func buildAuthorizeURL(appURL, challenge, state string, port int, label string) string {
	u := appURL + "/cli/auth"
	q := url.Values{}
	q.Set("challenge", challenge)
	q.Set("state", state)
	q.Set("port", strconv.Itoa(port))
	q.Set("response_mode", "form_post")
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

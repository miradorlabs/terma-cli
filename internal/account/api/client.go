package api

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/httpconn"
)

const (
	userAgentPrefix = "terma-cli/"

	projectHeader = "X-Mirador-Project"

	maxPlainErrorLen = 200
)

type Client struct {
	baseURL   string
	authURL   string
	http      *http.Client
	version   string
	userAgent string

	dir            string
	profile        string
	apiKey         string
	installationID string

	mu         sync.Mutex
	credential *auth.Credential
	tokenGen   uint64
	unsaved    []string
	holds      []func()
	refused    string
	refreshing chan struct{}

	refusedAccess string

	projectID string
}

type Options struct {
	Version         string
	ProjectID       string
	Timeout         time.Duration
	Credential      *auth.Credential
	UserAgentPrefix string
}

func New(cfg *config.Config, opts Options) (*Client, error) {
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	c := &Client{
		baseURL:    strings.TrimRight(cfg.APIURL, "/"),
		authURL:    strings.TrimRight(cfg.AuthURL, "/"),
		http:       newHTTPClient(timeout),
		version:    opts.Version,
		userAgent:  cmp.Or(opts.UserAgentPrefix, userAgentPrefix),
		dir:        cfg.Dir,
		profile:    cfg.ProfileName,
		apiKey:     cfg.APIKey,
		projectID:  cmp.Or(opts.ProjectID, cfg.ProjectID),
		refreshing: make(chan struct{}, 1),
	}
	if c.apiKey != "" {
		return c, nil
	}

	cred := opts.Credential
	if cred == nil {
		loaded, err := auth.LoadCredential(cfg.Dir, cfg.ProfileName)
		if err != nil {
			return nil, err
		}
		cred = loaded
	}
	if err := cred.CheckEnvironment(c.authURL); err != nil {
		return nil, err
	}
	c.credential = cred
	return c, nil
}

func NewAnonymous(authURL, version string) *Client {
	return &Client{
		authURL:    strings.TrimRight(authURL, "/"),
		http:       newHTTPClient(30 * time.Second),
		version:    version,
		refreshing: make(chan struct{}, 1),
	}
}

func NewSignIn(authURL, version, installationID string) *Client {
	c := NewAnonymous(authURL, version)
	c.installationID = installationID
	return c
}

func newHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Transport: httpconn.Shared, Timeout: timeout, CheckRedirect: refuseRedirects}
}

var (
	ErrRedirectRefused = errors.New("the Terma API does not redirect API requests")
	ErrCaptivePortal   = errors.New("the network answered with a web page instead of the Terma API (a captive portal or proxy sign-in page?)")
)

func refuseRedirects(req *http.Request, _ []*http.Request) error {
	return fmt.Errorf("refusing to follow redirect to %s: %w", req.URL.Host, ErrRedirectRefused)
}

func (c *Client) BaseURL() string { return c.baseURL }

func (c *Client) CloseIdleConnections() {
	if c != nil && c.http != nil {
		c.http.CloseIdleConnections()
	}
}

func markHost(err error, h host) error {
	if h != authHost {
		return err
	}
	if apiErr, ok := errors.AsType[*Error](err); ok {
		apiErr.FromAuthHost = true
	}
	return err
}

type host int

const (
	dataHost host = iota
	authHost
)

func (c *Client) baseFor(h host) string {
	if h == authHost {
		return c.authURL
	}
	return c.baseURL
}

func (c *Client) ProjectID() string { return c.projectID }

func (c *Client) Credential() *auth.Credential {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.credential
}

func (c *Client) Get(ctx context.Context, path string, query url.Values, out any) error {
	_, err := c.do(ctx, dataHost, http.MethodGet, path, query, nil, nil, out)
	return err
}

func (c *Client) Post(ctx context.Context, path string, body, out any) error {
	_, err := c.do(ctx, dataHost, http.MethodPost, path, nil, nil, body, out)
	return err
}

type Meta struct {
	StatusCode int
	ETag       string
}

func (m *Meta) Created() bool { return m != nil && m.StatusCode == http.StatusCreated }

func IsNotFound(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

func (c *Client) GetWithMeta(ctx context.Context, path string, query url.Values, out any) (*Meta, error) {
	return c.do(ctx, dataHost, http.MethodGet, path, query, nil, nil, out)
}

type Precondition struct {
	CreateOnly  bool
	ReplaceETag string
}

func (p Precondition) header() (string, string, error) {
	switch {
	case p.CreateOnly && p.ReplaceETag != "":
		return "", "", errors.New("a write is either a create or a replace, not both")
	case p.CreateOnly:
		return "If-None-Match", "*", nil
	case p.ReplaceETag != "":
		return "If-Match", p.ReplaceETag, nil
	default:
		return "", "", errors.New("a write needs a precondition: --create to add, or a prior read's etag to replace")
	}
}

func (c *Client) Put(ctx context.Context, path string, pre Precondition, body, out any) (*Meta, error) {
	name, value, err := pre.header()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, dataHost, http.MethodPut, path, nil, http.Header{name: []string{value}}, body, out)
}

func (c *Client) Delete(ctx context.Context, path, etag string) error {
	if etag == "" {
		return errors.New("delete needs the etag of the revision to remove")
	}
	_, err := c.do(ctx, dataHost, http.MethodDelete, path, nil, http.Header{"If-Match": []string{etag}}, nil, nil)
	return err
}

func (c *Client) AuthGet(ctx context.Context, path string, query url.Values, out any) error {
	_, err := c.do(ctx, authHost, http.MethodGet, path, query, nil, nil, out)
	return err
}

func (c *Client) AuthPost(ctx context.Context, path string, body, out any) error {
	_, err := c.do(ctx, authHost, http.MethodPost, path, nil, nil, body, out)
	return err
}

func (c *Client) do(ctx context.Context, h host, method, path string, query url.Values, headers http.Header, body, out any) (*Meta, error) {
	if c.retired() {
		return nil, errRetired
	}
	if err := c.refreshIfNeeded(ctx); err != nil {
		return nil, err
	}

	gen := c.currentGen()
	resp, err := c.attempt(ctx, h, method, path, query, headers, body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode == http.StatusUnauthorized && c.canRefresh() {
		refusal := markHost(parseError(resp), h)
		resp.Body.Close()
		apiErr, isAPI := errors.AsType[*Error](refusal)
		if isAPI && apiErr.SignInRetired() {
			c.markRetired()
			return &Meta{StatusCode: resp.StatusCode}, fmt.Errorf("%w: %w", errRetired, refusal)
		}
		if isAPI && apiErr.WebPage {
			return &Meta{StatusCode: resp.StatusCode}, refusal
		}
		c.noteRefused(TokenSHA256(strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer ")))
		refused := func(held, current *auth.Credential) bool {
			return current.AccessToken == held.AccessToken || current.Expired()
		}
		if refreshErr := c.refreshIfCurrent(ctx, gen, refused); refreshErr != nil {
			return nil, refreshErr
		}
		resp, err = c.attempt(ctx, h, method, path, query, headers, body)
		if err != nil {
			return nil, err
		}
	}
	defer resp.Body.Close()

	meta := &Meta{StatusCode: resp.StatusCode, ETag: resp.Header.Get("ETag")}
	if resp.StatusCode == http.StatusNotModified && method == http.MethodGet && headers.Get("If-None-Match") != "" {
		_, _ = io.Copy(io.Discard, resp.Body)
		return meta, nil
	}
	err = markHost(decode(resp, out), h)
	if apiErr, ok := errors.AsType[*Error](err); ok && apiErr.SignInRetired() {
		c.markRetired()
		return meta, fmt.Errorf("%w: %w", errRetired, err)
	}
	return meta, err
}

var errRetired = fmt.Errorf("%w: %w", auth.ErrSignInRetired, auth.ErrNotLoggedIn)

func (c *Client) retired() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.credential != nil && !c.credential.RetiredAt.IsZero()
}

func (c *Client) MarkRetired() { c.markRetired() }

func (c *Client) markRetired() {
	cred := c.retireHeld()
	if c.profile != "" && cred != nil && cred.SessionID != "" {
		_ = auth.MarkRetired(c.dir, c.profile, cred.SessionID)
	}
}

func (c *Client) retireHeld() *auth.Credential {
	c.mu.Lock()
	defer c.mu.Unlock()
	cred := c.credential
	if cred != nil && cred.RetiredAt.IsZero() {
		marked := *cred
		marked.RetiredAt = time.Now().UTC()
		c.credential = &marked
	}
	return cred
}

type dataAttemptKey struct{}

func WithBeforeDataAttempt(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, dataAttemptKey{}, check)
}

func (c *Client) attempt(ctx context.Context, h host, method, path string, query url.Values, headers http.Header, body any) (*http.Response, error) {
	req, err := c.newRequest(ctx, h, method, path, query, headers, body)
	if err != nil {
		return nil, err
	}
	if check, ok := ctx.Value(dataAttemptKey{}).(func(context.Context) error); h == dataHost && ok {
		if err := check(ctx); err != nil {
			return nil, err
		}
	}
	return c.send(req)
}

func (c *Client) attemptAs(ctx context.Context, h host, method, path string, body any, withCredential bool) (*http.Response, error) {
	req, err := c.newRequest(ctx, h, method, path, nil, nil, body)
	if err != nil {
		return nil, err
	}
	if !withCredential {
		req.Header.Del("Authorization")
	}
	return c.send(req)
}

func (c *Client) send(req *http.Request) (*http.Response, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		if req.Context().Err() == nil {
			c.http.CloseIdleConnections()
		}
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			urlErr.URL = req.URL.Scheme + "://" + req.URL.Host
		}
		return nil, err
	}
	return resp, nil
}

func (c *Client) newRequest(ctx context.Context, h host, method, path string, query url.Values, headers http.Header, body any) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode request body: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	target := c.baseFor(h) + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", cmp.Or(c.userAgent, userAgentPrefix)+c.version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, values := range headers {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}

	c.mu.Lock()
	switch {
	case c.apiKey != "":
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	case c.credential != nil:
		req.Header.Set("Authorization", "Bearer "+c.credential.AccessToken)
	}
	c.mu.Unlock()

	if h == dataHost && c.apiKey == "" && c.projectID != "" {
		req.Header.Set(projectHeader, c.projectID)
	}

	return req, nil
}

func decode(resp *http.Response, out any) error {
	if resp.StatusCode >= 400 {
		return parseError(resp)
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if l, ok := out.(limited); ok {
		return l.decode(resp)
	}
	br := bufio.NewReader(resp.Body)
	if looksLikeWebPage(resp.Header.Get("Content-Type"), br) {
		_, _ = io.Copy(io.Discard, br)
		return ErrCaptivePortal
	}
	if err := json.NewDecoder(br).Decode(out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

func looksLikeWebPage(contentType string, br *bufio.Reader) bool {
	if mt, _, err := mime.ParseMediaType(contentType); err == nil && (mt == "text/html" || mt == "application/xhtml+xml") {
		return true
	}
	for {
		b, err := br.Peek(1)
		if err != nil || len(b) == 0 {
			return false
		}
		switch b[0] {
		case ' ', '\t', '\r', '\n':
			_, _ = br.ReadByte()
		case '<':
			return true
		default:
			return false
		}
	}
}

package skillinstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultArchiveBaseURL  = "https://codeload.github.com"
	maxArchiveBytes        = 250 * 1024 * 1024
	maxRedirects           = 5
	defaultDialTimeout     = 15 * time.Second
	defaultHeaderTimeout   = 30 * time.Second
	defaultIdleReadTimeout = 30 * time.Second
)

type BundleFetcher interface {
	Fetch(ctx context.Context, src Source) (*SkillBundle, error)
}

type GitHubBundleFetcher struct {
	Client          *http.Client
	ArchiveBaseURL  string
	MaxArchiveBytes int64
	IdleReadTimeout time.Duration
}

func (f *GitHubBundleFetcher) Fetch(ctx context.Context, src Source) (*SkillBundle, error) {
	baseURL := strings.TrimRight(f.ArchiveBaseURL, "/")
	if baseURL == "" {
		baseURL = defaultArchiveBaseURL
	}
	archiveURL := fmt.Sprintf("%s/%s/%s/tar.gz/HEAD", baseURL, src.Owner, src.Repo)

	client := f.Client
	if client == nil {
		client = newSafeHTTPClient()
	}

	archiveLimit := f.MaxArchiveBytes
	if archiveLimit <= 0 {
		archiveLimit = maxArchiveBytes
	}
	idleTimeout := f.IdleReadTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultIdleReadTimeout
	}

	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build archive request: %w", err)
	}
	req.Header.Set("User-Agent", "terma-cli")
	req.Header.Set("Accept", "application/gzip, application/octet-stream")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download skill repository %s/%s: %w", src.Owner, src.Repo, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("download skill repository %s/%s: repository not found or private (HTTP 404)", src.Owner, src.Repo)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download skill repository %s/%s: unexpected HTTP status %d", src.Owner, src.Repo, resp.StatusCode)
	}

	tmpFile, err := os.CreateTemp("", "terma-skill-archive-*.tar.gz")
	if err != nil {
		return nil, fmt.Errorf("create temporary archive file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return nil, fmt.Errorf("restrict temporary archive permissions: %w", err)
	}

	var timedOut atomic.Bool
	idleTimer := time.AfterFunc(idleTimeout, func() {
		timedOut.Store(true)
		cancelReq()
	})
	defer idleTimer.Stop()

	body := &idleTimeoutReader{
		r:       resp.Body,
		timer:   idleTimer,
		timeout: idleTimeout,
	}

	written, err := io.Copy(tmpFile, io.LimitReader(body, archiveLimit+1))
	idleTimer.Stop()
	if err != nil {
		if timedOut.Load() {
			return nil, fmt.Errorf("read skill archive: timed out waiting for data (%s idle)", idleTimeout)
		}
		return nil, fmt.Errorf("read skill archive: %w", err)
	}
	if written > archiveLimit {
		return nil, fmt.Errorf("skill repository archive is too large to install (exceeds %d bytes)", archiveLimit)
	}

	return extractSkillBundleFromReadSeeker(tmpFile, src)
}

type idleTimeoutReader struct {
	r       io.Reader
	timer   *time.Timer
	timeout time.Duration
}

func (i *idleTimeoutReader) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if n > 0 {
		i.timer.Reset(i.timeout)
	}
	return n, err
}

func newSafeHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{
		Timeout:   defaultDialTimeout,
		KeepAlive: 30 * time.Second,
	}).DialContext
	transport.TLSHandshakeTimeout = defaultDialTimeout
	transport.ResponseHeaderTimeout = defaultHeaderTimeout
	transport.IdleConnTimeout = 60 * time.Second

	return &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects while downloading skill archive")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("refused non-https redirect while downloading skill archive")
			}
			if port := req.URL.Port(); port != "" && port != "443" {
				return fmt.Errorf("refused redirect to non-standard port %q while downloading skill archive", port)
			}
			if !isTrustedArchiveHost(req.URL.Hostname()) {
				return fmt.Errorf("refused redirect to untrusted host %q", req.URL.Hostname())
			}
			return nil
		},
	}
}

func isTrustedArchiveHost(host string) bool {
	return strings.EqualFold(strings.TrimSpace(host), "codeload.github.com")
}

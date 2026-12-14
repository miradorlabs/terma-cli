package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const Repo = "miradorlabs/terma-cli"

const BinaryName = "terma"

const CommandCheckInterval = time.Hour

const RetryInterval = 15 * time.Minute

const AttemptInterval = 24 * time.Hour

const maxDownload = 256 << 20

const userAgentPrefix = "terma-cli/"

type Release struct {
	TagName     string    `json:"tag_name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	Assets      []Asset   `json:"assets"`
	PublishedAt time.Time `json:"published_at"`
}

type Asset struct {
	Name  string `json:"name"`
	URL   string `json:"browser_download_url"`
	Size  int64  `json:"size"`
	State string `json:"state,omitempty"`
}

func (a Asset) uploaded() bool { return a.State == "" || a.State == "uploaded" }

func (r Release) Version() string { return strings.TrimPrefix(r.TagName, "v") }

type Client struct {
	HTTP         *http.Client
	BaseURL      string
	Version      string
	ReleaseKeys  []ed25519.PublicKey
	Binary       os.FileInfo
	RunsHomebrew bool
	PostUpdate   func(ctx context.Context, terma string)
	upgrade      func(ctx context.Context, m Manager, r UpgradeRequest) (string, error)
	installed    string
}

func (c *Client) httpClient() *http.Client {
	client := &http.Client{Timeout: 30 * time.Second}
	if c.HTTP != nil {
		configured := *c.HTTP
		client = &configured
	}
	previous := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := c.checkDownloadOrigin(req.URL.String()); err != nil {
			return err
		}
		if previous != nil {
			return previous(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return client
}

func (c *Client) base() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return "https://api.github.com"
}

var ErrNoRelease = errors.New("no published release is available")

var ErrReplaced = errors.New("another install replaced terma meanwhile; run `terma update` again")

func (c *Client) Latest(ctx context.Context) (*Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base()+"/repos/"+Repo+"/releases/latest", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", userAgentPrefix+c.Version)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoRelease
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("github releases: HTTP %d", resp.StatusCode)
	}
	var rel Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return nil, err
	}
	if !IsRelease(rel.TagName) || rel.Draft || rel.Prerelease {
		return nil, errors.New("github releases: latest is not a valid published release")
	}
	return &rel, nil
}

func AssetName(goos, goarch string) string {
	arch := goarch
	if goarch == "amd64" {
		arch = "x86_64"
	}
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return BinaryName + "_" + strings.ToUpper(goos[:1]) + goos[1:] + "_" + arch + ext
}

func PickAsset(rel *Release, goos, goarch string) (archive, checksums, signature *Asset, err error) {
	want := AssetName(goos, goarch)
	for i := range rel.Assets {
		if !rel.Assets[i].uploaded() {
			continue
		}
		switch rel.Assets[i].Name {
		case want:
			archive = &rel.Assets[i]
		case checksumsName:
			checksums = &rel.Assets[i]
		case SignatureName:
			signature = &rel.Assets[i]
		}
	}
	if archive == nil {
		return nil, nil, nil, fmt.Errorf("release %s has no asset for %s/%s (%s): %w", rel.TagName, goos, goarch, want, ErrNotReady)
	}
	if checksums == nil {
		return nil, nil, nil, fmt.Errorf("release %s has no %s: %w", rel.TagName, checksumsName, ErrNotReady)
	}
	if signature == nil {
		return nil, nil, nil, fmt.Errorf("release %s has no %s: %w (%w)", rel.TagName, SignatureName, ErrUnsigned, ErrNotReady)
	}
	return archive, checksums, signature, nil
}

func ParseChecksums(r io.Reader) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 2 {
			continue
		}
		digest := strings.ToLower(fields[0])
		if _, err := hex.DecodeString(digest); err != nil {
			continue
		}
		out[fields[1]] = digest
	}
	return out
}

func (c *Client) Apply(ctx context.Context, rel *Release, exePath string, out io.Writer) (string, error) {
	archive, sums, signature, err := PickAsset(rel, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	sumsBody, err := c.get(ctx, sums.URL)
	if err != nil {
		return "", err
	}
	sig, err := c.getUpTo(ctx, signature.URL, maxSignature+1)
	if err != nil {
		return "", err
	}
	if err := Verify(c.keys(), rel.TagName, sumsBody, sig); err != nil {
		return "", fmt.Errorf("release %s: %w", rel.TagName, err)
	}
	want := ParseChecksums(bytes.NewReader(sumsBody))[archive.Name]
	if want == "" {
		return "", fmt.Errorf("checksums.txt has no entry for %s", archive.Name)
	}
	if out != nil {
		fmt.Fprintf(out, "Downloading %s (%d KB)...\n", archive.Name, archive.Size/1024)
	}
	data, err := c.get(ctx, archive.URL)
	if err != nil {
		return "", err
	}
	got := sha256.Sum256(data)
	if hex.EncodeToString(got[:]) != want {
		return "", fmt.Errorf("checksum mismatch for %s — refusing to install", archive.Name)
	}
	binary, err := extractBinaryFor(runtime.GOOS, data)
	if err != nil {
		return "", err
	}
	if c.Replaced(exePath) {
		return "", ErrReplaced
	}
	if err := replaceExecutable(exePath, binary); err != nil {
		return "", err
	}
	c.adopt(rel.Version(), exePath)
	return rel.Version(), nil
}

func (c *Client) get(ctx context.Context, target string) ([]byte, error) {
	return c.getUpTo(ctx, target, maxDownload)
}

func (c *Client) getUpTo(ctx context.Context, target string, limit int64) ([]byte, error) {
	if err := c.checkDownloadOrigin(target); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgentPrefix+c.Version)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: HTTP %d", target, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

func (c *Client) checkDownloadOrigin(target string) error {
	u, err := url.Parse(target)
	if err != nil {
		return fmt.Errorf("invalid download URL %q: %w", target, err)
	}
	if u.Host == "" {
		return fmt.Errorf("invalid download URL %q: missing host", target)
	}
	if u.Scheme == "https" && isGitHubHost(u.Hostname()) {
		return nil
	}
	if c.BaseURL != "" {
		if base, err := url.Parse(c.base()); err == nil && base.Host != "" &&
			u.Scheme == base.Scheme && u.Host == base.Host {
			return nil
		}
	}
	return fmt.Errorf(
		"refusing to download a release asset from %q: release downloads must come from GitHub over https", target)
}

func isGitHubHost(host string) bool {
	for _, domain := range []string{"github.com", "githubusercontent.com"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

func extractBinaryFor(goos string, archive []byte) ([]byte, error) {
	if goos != "windows" {
		return extractBinary(archive)
	}
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().Mode().IsRegular() && path.Base(f.Name) == BinaryName+".exe" {
			rc, err := f.Open()
			if err != nil {
				return nil, fmt.Errorf("read archive: %w", err)
			}
			defer func() { _ = rc.Close() }()
			return io.ReadAll(io.LimitReader(rc, maxDownload))
		}
	}
	return nil, errors.New("archive does not contain terma.exe")
}

func extractBinary(archive []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == BinaryName {
			return io.ReadAll(io.LimitReader(tr, maxDownload))
		}
	}
	return nil, errors.New("archive does not contain the terma binary")
}

func replaceExecutable(exePath string, binary []byte) error {
	resolved, err := filepath.EvalSymlinks(exePath)
	if err == nil {
		exePath = resolved
	}
	info, err := os.Stat(exePath)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(exePath), "."+BinaryName+"-update-*")
	if err != nil {
		return fmt.Errorf("cannot write next to %s (try with sudo, or reinstall with the install script): %w", exePath, err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(binary); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm() | 0o111); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := swapExecutable(runtime.GOOS, name, exePath); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func swapExecutable(goos, next, exePath string) error {
	if goos != "windows" {
		return os.Rename(next, exePath)
	}
	old := exePath + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exePath, old); err != nil {
		return fmt.Errorf("move the running terma aside: %w", err)
	}
	if err := os.Rename(next, exePath); err != nil {
		_ = os.Rename(old, exePath)
		return err
	}
	return nil
}

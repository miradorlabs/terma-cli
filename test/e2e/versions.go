package e2e

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

type Binary struct {
	Harness   string
	Version   string
	Path      string
	Installed bool
}

func (b Binary) Label() string {
	if b.Installed {
		return "installed-" + b.Version
	}
	return "v" + b.Version
}

func versionsDir() string {
	if d := os.Getenv("TERMA_E2E_VERSIONS_DIR"); d != "" {
		return d
	}
	return "versions"
}

func ClaudeBinaries(t *testing.T) []Binary {
	t.Helper()
	return resolve(t, "claude", os.Getenv("TERMA_E2E_CLAUDE_VERSIONS"), claudeVersionList, ensureClaude)
}

func CodexBinaries(t *testing.T) []Binary {
	t.Helper()
	return resolve(t, "codex", os.Getenv("TERMA_E2E_CODEX_VERSIONS"), codexVersionList, ensureCodex)
}

func selected(harness string) bool {
	only := os.Getenv("TERMA_E2E_ONLY")
	return only == "" || listed(only, harness) || listed(only, agentOf(harness))
}

func skipUnlessSelected(t *testing.T, harness string) {
	t.Helper()
	if !selected(harness) {
		t.Skipf("%s is not among TERMA_E2E_ONLY (%s)", harness, os.Getenv("TERMA_E2E_ONLY"))
	}
}

func unrestricted(t *testing.T) {
	t.Setenv("TERMA_E2E_ONLY", "")
}

func installEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		name = strings.ToUpper(name)
		return strings.Contains(name, "PASSWORD") || slices.ContainsFunc([]string{"_KEY", "_TOKEN", "_SECRET", "_AUTH"},
			func(suffix string) bool { return strings.HasSuffix(name, suffix) })
	})
}

func listed(list, harness string) bool {
	for h := range strings.SplitSeq(list, ",") {
		if strings.TrimSpace(h) == harness {
			return true
		}
	}
	return false
}

func resolve(t *testing.T, harness, spec string, list func() ([]string, error), ensure func(string) (string, error)) []Binary {
	t.Helper()
	if h := harnessOf(t); h == "" || h == harness {
		skipUnlessSelected(t, harness)
	}
	if spec == "" {
		spec = "installed,last3"
	}
	var out []Binary
	seen := map[string]bool{}
	add := func(b Binary) {
		if b.Version == "" || seen[b.Version] {
			return
		}
		seen[b.Version] = true
		out = append(out, b)
	}
	for part := range strings.SplitSeq(spec, ",") {
		part = strings.TrimSpace(part)
		switch {
		case part == "":
		case part == "installed":
			if path, err := exec_LookPath(harness); err == nil {
				add(Binary{Harness: harness, Version: numberOf(Version(path)), Path: path, Installed: true})
			} else {
				Note(harness+"/versions", "no installed "+harness+" on PATH")
			}
		case strings.HasPrefix(part, "last"), part == "checked":
			versions, err := list()
			if err != nil {
				t.Fatalf("list %s versions: %v", harness, err)
			}
			n := fallbackLast
			if part != "checked" {
				if n, err = strconv.Atoi(strings.TrimPrefix(part, "last")); err != nil || n <= 0 {
					t.Fatalf("bad version spec %q", part)
				}
			} else if since, why := checkedBuilds(harness, versions); why == "" {
				versions, n = since, len(since)
			} else {
				Note(harness+"/versions", why+": testing the last "+strconv.Itoa(fallbackLast)+" releases")
			}
			if len(versions) > n {
				versions = versions[len(versions)-n:]
			}
			for _, v := range versions {
				if seen[v] {
					continue
				}
				path, err := ensure(v)
				if err != nil {
					t.Fatalf("fetch %s %s: %v", harness, v, err)
				}
				add(Binary{Harness: harness, Version: v, Path: path})
			}
		default:
			path, err := ensure(part)
			if err != nil {
				t.Fatalf("fetch %s %s: %v", harness, part, err)
			}
			add(Binary{Harness: harness, Version: part, Path: path})
		}
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[i].Version, out[j].Version) })
	return out
}

func numberOf(line string) string {
	for f := range strings.FieldsSeq(line) {
		if _, after, ok := strings.Cut(f, "/"); ok {
			f = after
		}
		f = strings.TrimPrefix(f, "v")
		if isRelease(f) {
			return f
		}
	}
	return ""
}

func isRelease(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if _, err := strconv.Atoi(p); err != nil {
			return false
		}
	}
	return true
}

func versionLess(a, b string) bool { return refdiff.VersionLess(a, b) }

var httpClient = &http.Client{Timeout: 5 * time.Minute}

var (
	fetchAttempts = 5
	fetchBackoff  = 3 * time.Second
)

var errNotFound = errors.New("HTTP 404")

const maxDownloadBytes = 512 << 20

func fetch(url string) ([]byte, error) {
	body, _, err := fetchWithLink(url)
	return body, err
}

func fetchWithLink(url string) ([]byte, string, error) {
	var err error
	for attempt := range fetchAttempts {
		if attempt > 0 {
			time.Sleep(fetchBackoff << (attempt - 1))
		}
		var body []byte
		var next string
		var retry bool
		body, next, retry, err = fetchOnce(url)
		if err == nil || !retry {
			return body, next, err
		}
	}
	return nil, "", err
}

func fetchOnce(url string) (body []byte, next string, retry bool, err error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, "", false, err
	}
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" && strings.HasPrefix(url, "https://api.github.com/") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, "", true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", false, fmt.Errorf("%s: %w", url, errNotFound)
	}
	if resp.StatusCode != 200 {
		return nil, "", resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxDownloadBytes+1))
	if err != nil {
		return nil, "", true, err
	}
	if int64(len(body)) > maxDownloadBytes {
		return nil, "", false, fmt.Errorf("%s: response exceeds %d bytes", url, maxDownloadBytes)
	}
	return body, NextLink(strings.Join(resp.Header.Values("Link"), ", ")), false, nil
}

func NextLink(header string) string {
	for part := range strings.SplitSeq(header, ",") {
		sections := strings.Split(strings.TrimSpace(part), ";")
		if len(sections) < 2 {
			continue
		}
		target := strings.TrimSpace(sections[0])
		if !strings.HasPrefix(target, "<") || !strings.HasSuffix(target, ">") {
			continue
		}
		for _, param := range sections[1:] {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(k), "rel") {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"`)
			if slices.ContainsFunc(strings.Fields(v), func(w string) bool { return strings.EqualFold(w, "next") }) {
				return target[1 : len(target)-1]
			}
		}
	}
	return ""
}

const claudeDownloadBase = "https://downloads.claude.ai/claude-code-releases"

func NewestClaude() (string, error) {
	data, err := fetch(claudeDownloadBase + "/latest")
	if err != nil {
		return "", err
	}
	version := strings.TrimSpace(string(data))
	if !isRelease(version) {
		return "", fmt.Errorf("claude latest: no version in %d bytes", len(data))
	}
	return version, nil
}

func ClaudeModels(version string) ([]string, error) {
	path, err := ensureClaude(version)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ModelsIn(data, "claude"), nil
}

func claudeVersionList() ([]string, error) { return npmReleases("@anthropic-ai/claude-code") }

func claudePlatform() string {
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	return runtime.GOOS + "-" + arch
}

func ensureClaude(version string) (string, error) {
	dir := filepath.Join(versionsDir(), "claude", version)
	path := filepath.Join(dir, "claude")
	if _, err := os.Stat(path); err == nil {
		return abs(path), nil
	}
	manifest, err := fetch(fmt.Sprintf("%s/%s/manifest.json", claudeDownloadBase, version))
	if err != nil {
		return "", err
	}
	var m struct {
		Platforms map[string]struct {
			Checksum string `json:"checksum"`
		} `json:"platforms"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		return "", fmt.Errorf("manifest %s: %w", version, err)
	}
	platform := claudePlatform()
	want := m.Platforms[platform].Checksum
	if len(want) != 64 {
		return "", fmt.Errorf("claude %s: no %s build in manifest", version, platform)
	}
	bin, err := fetch(fmt.Sprintf("%s/%s/%s/claude", claudeDownloadBase, version, platform))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(bin)
	if hex.EncodeToString(sum[:]) != want {
		return "", fmt.Errorf("claude %s: checksum mismatch", version)
	}
	if err := writeBuild(path, bin); err != nil {
		return "", err
	}
	return abs(path), nil
}

func codexVersionList() ([]string, error) {
	return npmReleases("@openai/codex")
}

func npmReleases(pkg string) ([]string, error) {
	data, err := fetch("https://registry.npmjs.org/" + pkg)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Versions map[string]json.RawMessage `json:"versions"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	var out []string
	for v := range doc.Versions {
		if isRelease(v) {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[i], out[j]) })
	return out, nil
}

func codexTriple() string {
	arch := map[string]string{"arm64": "aarch64", "amd64": "x86_64"}[runtime.GOARCH]
	switch runtime.GOOS {
	case "darwin":
		return arch + "-apple-darwin"
	default:
		return arch + "-unknown-linux-musl"
	}
}

func ensureCodex(version string) (string, error) {
	path, err := ensureCodexExecutable(version, "codex")
	if err != nil {
		return "", err
	}
	if !versionLess(version, "0.153.3") {
		if _, err := ensureCodexExecutable(version, "codex-code-mode-host"); err != nil {
			return "", err
		}
	}
	if runtime.GOOS == "linux" {
		if _, err := ensureCodexExecutable(version, "bwrap"); err != nil && !errors.Is(err, errNotFound) {
			return "", fmt.Errorf("codex %s bwrap: %w", version, err)
		}
	}
	return path, nil
}

func ensureCodexExecutable(version, name string) (string, error) {
	dir := filepath.Join(versionsDir(), "codex", version)
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return abs(path), nil
	}
	triple := codexTriple()
	url := fmt.Sprintf("https://github.com/openai/codex/releases/download/rust-v%s/%s-%s.tar.gz", version, name, triple)
	data, err := fetch(url)
	if err != nil {
		return "", err
	}
	gz, err := gzip.NewReader(strings.NewReader(string(data)))
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return "", fmt.Errorf("codex %s: no binary in %s", version, url)
		}
		if err != nil {
			return "", err
		}
		if h.Typeflag != tar.TypeReg || (filepath.Base(h.Name) != name && filepath.Base(h.Name) != name+"-"+triple) {
			continue
		}
		bin, err := io.ReadAll(io.LimitReader(tr, 512<<20))
		if err != nil {
			return "", err
		}
		if err := writeBuild(path, bin); err != nil {
			return "", err
		}
		return abs(path), nil
	}
}

func abs(p string) string {
	a, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return a
}

const fallbackLast = 3

const maxSinceChecked = 5

func checkedBuilds(harness string, releases []string) (builds []string, why string) {
	return checkedBuildsOn(runtime.GOOS+"/"+runtime.GOARCH, harness, releases)
}

func checkedBuildsOn(platform, harness string, releases []string) (builds []string, why string) {
	path := os.Getenv("TERMA_E2E_CHECKED")
	if path == "" {
		return nil, "no history of checked builds (TERMA_E2E_CHECKED)"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "the history of checked builds is unreadable"
	}
	var history []CompatRow
	if err := json.Unmarshal(data, &history); err != nil {
		return nil, "the history of checked builds is unreadable"
	}
	var checked []string
	for _, e := range history {
		if e.Harness == harness && e.Platform == platform && (e.Result == "pass" || e.Result == "fail") {
			checked = append(checked, e.Version)
		}
	}
	builds = sinceChecked(releases, checked, maxSinceChecked)
	if len(builds) == 0 {
		return nil, "the history has checked no " + harness + " release on " + platform
	}
	return builds, ""
}

func sinceChecked(releases, checked []string, max int) []string {
	newest := ""
	for _, v := range checked {
		if isRelease(v) && (newest == "" || versionLess(newest, v)) {
			newest = v
		}
	}
	if newest == "" {
		return nil
	}
	var after []string
	for _, v := range releases {
		if versionLess(newest, v) {
			after = append(after, v)
		}
	}
	sort.Slice(after, func(i, j int) bool { return versionLess(after[i], after[j]) })
	if len(after) > max {
		after = after[len(after)-max:]
	}
	var out []string
	for _, v := range releases {
		if v == newest {
			out = append(out, v)
			break
		}
	}
	return append(out, after...)
}

var pathNameRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]*$`)

func CheckPathName(kind, name string) error {
	if !pathNameRE.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("refusing %s %q to name a file: want a letter or digit, then letters, digits and . + _ -, and no \"..\"", kind, name)
	}
	return nil
}

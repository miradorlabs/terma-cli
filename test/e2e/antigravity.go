package e2e

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const antigravityRepo = "google-antigravity/antigravity-cli"

func AntigravityBinaries(t *testing.T) []Binary {
	t.Helper()
	if h := harnessOf(t); h == "" || h == "antigravity" {
		skipUnlessSelected(t, "antigravity")
	}
	spec := cmp.Or(os.Getenv("TERMA_E2E_ANTIGRAVITY_VERSIONS"), "installed")
	var out []Binary
	var rest []string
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
		if part != "installed" {
			if part != "" {
				rest = append(rest, part)
			}
			continue
		}
		found := false
		for _, name := range []string{"agy", "antigravity"} {
			if path, err := exec_LookPath(name); err == nil {
				add(Binary{Harness: "antigravity", Version: numberOf(Version(path)), Path: path, Installed: true})
				found = true
				break
			}
		}
		if !found {
			Note("antigravity/versions", "no installed agy on PATH")
		}
	}
	if len(rest) > 0 {
		for _, b := range resolve(t, "antigravity", strings.Join(rest, ","), antigravityReleases, ensureAntigravity) {
			add(b)
		}
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[i].Version, out[j].Version) })
	return out
}

func forEachAntigravity(t *testing.T, run func(t *testing.T, b Binary)) {
	t.Helper()
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	builds := AntigravityBinaries(t)
	if len(builds) == 0 {
		t.Skip("no Antigravity CLI build to test")
	}
	for _, b := range builds {
		t.Run(b.Label(), func(t *testing.T) { scenarioOfBuild(t, b); run(t, b) })
	}
}

const maxGitHubReleasePages = 50

var (
	antigravityAPIBase      = "https://api.github.com"
	antigravityDownloadBase = "https://github.com"

	antigravityReleasesOnce sync.Once
	antigravityReleasesList []string
	antigravityReleasesErr  error
)

func antigravityReleases() ([]string, error) {
	antigravityReleasesOnce.Do(func() {
		antigravityReleasesList, antigravityReleasesErr = loadAntigravityReleases()
	})
	return slices.Clone(antigravityReleasesList), antigravityReleasesErr
}

func loadAntigravityReleases() ([]string, error) {
	seen := map[string]bool{}
	seenURL := map[string]bool{}
	var out []string
	next := antigravityAPIBase + "/repos/" + antigravityRepo + "/releases?per_page=100"
	for page := 0; next != "" && page < maxGitHubReleasePages && !seenURL[next]; page++ {
		seenURL[next] = true
		data, nextURL, err := fetchWithLink(next)
		if err != nil {
			return nil, err
		}
		var rels []struct {
			TagName    string `json:"tag_name"`
			Draft      bool   `json:"draft"`
			Prerelease bool   `json:"prerelease"`
		}
		if err := json.Unmarshal(data, &rels); err != nil {
			return nil, err
		}
		for _, r := range rels {
			if r.Draft || r.Prerelease {
				continue
			}
			v := strings.TrimPrefix(r.TagName, "v")
			if isRelease(v) && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
		next = nextURL
	}
	sort.Slice(out, func(i, j int) bool { return versionLess(out[i], out[j]) })
	return out, nil
}

func antigravityAsset(goos, goarch string) (string, error) {
	osName := map[string]string{"darwin": "mac", "linux": "linux", "windows": "windows"}[goos]
	archName := map[string]string{"arm64": "arm64", "amd64": "x64"}[goarch]
	if osName == "" || archName == "" {
		return "", fmt.Errorf("unsupported platform %s/%s", goos, goarch)
	}
	if goos == "windows" {
		return fmt.Sprintf("agy_cli_%s_%s.zip", osName, archName), nil
	}
	return fmt.Sprintf("agy_cli_%s_%s.tar.gz", osName, archName), nil
}

func ensureAntigravity(version string) (string, error) {
	if err := CheckPathName("antigravity version", version); err != nil {
		return "", err
	}
	path := filepath.Join(versionsDir(), "antigravity", version, exeName("agy"))
	if _, err := os.Stat(path); err == nil {
		return abs(path), nil
	}
	asset, err := antigravityAsset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", fmt.Errorf("antigravity %s: %w", version, err)
	}
	url := fmt.Sprintf("%s/%s/releases/download/%s/%s", antigravityDownloadBase, antigravityRepo, version, asset)
	data, err := fetch(url)
	if errors.Is(err, errNotFound) && !strings.HasPrefix(version, "v") {
		url = fmt.Sprintf("%s/%s/releases/download/v%s/%s", antigravityDownloadBase, antigravityRepo, version, asset)
		data, err = fetch(url)
	}
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(asset, ".zip") {
		return unzipAntigravity(version, url, path, data)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return "", fmt.Errorf("antigravity %s: no binary in %s", version, url)
		}
		if err != nil {
			return "", err
		}
		base := filepath.Base(h.Name)
		if h.Typeflag != tar.TypeReg || (base != "antigravity" && base != "agy") {
			continue
		}
		bin, err := io.ReadAll(io.LimitReader(tr, maxDownloadBytes+1))
		if err != nil {
			return "", err
		}
		if int64(len(bin)) > maxDownloadBytes {
			return "", fmt.Errorf("antigravity %s: binary exceeds %d bytes", version, maxDownloadBytes)
		}
		if err := writeBuild(path, bin); err != nil {
			return "", err
		}
		return abs(path), nil
	}
}

func (sb *Sandbox) UseAntigravity(b Binary, url string) {
	sb.T.Helper()
	_ = os.Remove(filepath.Join(sb.pathDir(), exeName("agy")))
	sb.LinkHarness(b.Path, "agy")
	sb.ExtraEnv = append(sb.ExtraEnv, "GEMINI_API_KEY=synthetic", "GOOGLE_GEMINI_BASE_URL="+url, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	settingsPath := filepath.Join(sb.Home, ".gemini", "antigravity-cli", "settings.json")
	if fileExists(settingsPath) {
		editJSON(sb.T, settingsPath, func(doc map[string]any) {
			doc["modelProvider"] = "gemini"
		})
		return
	}
	sb.writeAbs(settingsPath, "{\n  \"modelProvider\": \"gemini\"\n}\n")
}

func (sb *Sandbox) setAntigravityHooks(bin string) {
	sb.T.Helper()
	quoted := shellWord(bin)
	entry := func(hook string, grouped bool) []any {
		inner := fmt.Sprintf("[ -x %s ] && %s hook --user %s || true", quoted, quoted, hook)
		h := map[string]any{"type": "command", "command": "sh -c " + shellWord(inner), "timeout": 10}
		if grouped {
			return []any{map[string]any{"matcher": "", "hooks": []any{h}}}
		}
		return []any{h}
	}
	hooks := map[string]any{
		"PreInvocation":  entry("antigravity-pre-invocation", false),
		"PostToolUse":    entry("antigravity-post-tool-use", true),
		"PostInvocation": entry("antigravity-post-invocation", false),
		"Stop":           entry("antigravity-stop", false),
	}
	data, _ := json.MarshalIndent(map[string]any{"terma": hooks}, "", "  ")
	sb.writeAbs(filepath.Join(sb.Home, ".gemini", "config", "hooks.json"), string(data)+"\n")
}

func (sb *Sandbox) AntigravityRun(b Binary, dir, prompt string, extra ...string) string {
	t := sb.T
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	args := append([]string{"-p", prompt, "--dangerously-skip-permissions", "--output-format", "json"}, extra...)
	cmd := exec.CommandContext(ctx, b.Path, args...)
	cmd.Dir = dir
	cmd.Env = sb.termaEnv()
	cmd.Stdin = nil
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("agy -p: %v\n%s\n%s", err, stdout.String(), tail(stderr.String(), 3000))
	}
	var res struct {
		ConversationID string `json:"conversation_id"`
		Status         string `json:"status"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil || res.ConversationID == "" {
		t.Fatalf("agy -p output: %v\n%s\n%s", err, stdout.String(), tail(stderr.String(), 3000))
	}
	return res.ConversationID
}

type antigravityCall struct {
	name string
	args map[string]any
}

func antigravityShellArgs(cmd string) map[string]any {
	return map[string]any{"CommandLine": cmd, "toolSummary": "Run probe command", "WaitMsBeforeAsync": 5000}
}

func antigravityProvider(calls *atomic.Int32, steps ...antigravityCall) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(r.URL.Path, ":countTokens") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"totalTokens":42}`)
			return
		}
		if !strings.Contains(r.URL.Path, "enerateContent") {
			http.NotFound(w, r)
			return
		}
		n := calls.Add(1)
		var req struct {
			Contents []struct {
				Parts []map[string]any `json:"parts"`
			} `json:"contents"`
			GenerationConfig map[string]any `json:"generationConfig"`
		}
		_ = json.Unmarshal(body, &req)
		answered := 0
		for _, c := range req.Contents {
			for _, p := range c.Parts {
				if _, ok := p["functionResponse"]; ok {
					answered++
				}
			}
		}
		var parts []any
		switch {
		case req.GenerationConfig["responseSchema"] != nil || req.GenerationConfig["responseJsonSchema"] != nil || req.GenerationConfig["responseMimeType"] == "application/json":
			parts = []any{map[string]any{"text": `{"title":"TERMA_TITLE"}`}}
		case answered < len(steps):
			step := steps[answered]
			parts = []any{map[string]any{"functionCall": map[string]any{"name": step.name, "args": step.args}}}
		default:
			parts = []any{map[string]any{"text": "TERMA_TELEMETRY_REPLY"}}
		}
		resp := map[string]any{
			"candidates":    []any{map[string]any{"content": map[string]any{"role": "model", "parts": parts}, "finishReason": "STOP", "index": 0}},
			"usageMetadata": map[string]any{"promptTokenCount": 100, "candidatesTokenCount": 7, "totalTokenCount": 107},
			"modelVersion":  "gemini-3.1-pro-preview",
			"responseId":    fmt.Sprintf("resp-%d", n),
		}
		data, _ := json.Marshal(resp)
		if !strings.Contains(r.URL.Path, "stream") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(data)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\r\n\r\n", data)
	})
}

func unzipAntigravity(version, url, path string, data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	for _, f := range zr.File {
		base := strings.ToLower(filepath.Base(f.Name))
		if f.FileInfo().IsDir() || (base != "antigravity.exe" && base != "agy.exe") {
			continue
		}
		if f.UncompressedSize64 > maxDownloadBytes {
			return "", fmt.Errorf("antigravity %s: binary exceeds %d bytes", version, maxDownloadBytes)
		}
		r, err := f.Open()
		if err != nil {
			return "", err
		}
		bin, err := io.ReadAll(io.LimitReader(r, maxDownloadBytes+1))
		_ = r.Close()
		if err != nil {
			return "", err
		}
		if err := writeBuild(path, bin); err != nil {
			return "", err
		}
		return abs(path), nil
	}
	return "", fmt.Errorf("antigravity %s: no binary in %s", version, url)
}

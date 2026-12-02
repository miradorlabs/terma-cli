package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	t.Parallel()
	cases := []struct {
		current, candidate string
		want               bool
	}{
		{"1.0.0", "1.0.1", true},
		{"v1.0.0", "v1.1.0", true},
		{"1.2.3", "1.2.3", false},
		{"1.2.3", "1.2.2", false},
		{"1.2.3", "2.0.0-rc1", true},
		{"2.0.0-rc1", "2.0.0", true},
		{"dev", "9.9.9", false},
		{"1.2.4-next", "1.2.4", false},
	}
	for _, c := range cases {
		if got := Newer(c.current, c.candidate); got != c.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", c.current, c.candidate, got, c.want)
		}
	}
}

func TestAssetNaming(t *testing.T) {
	t.Parallel()
	if got := AssetName("darwin", "arm64"); got != "terma_Darwin_arm64.tar.gz" {
		t.Fatalf("got %s", got)
	}
	if got := AssetName("linux", "amd64"); got != "terma_Linux_x86_64.tar.gz" {
		t.Fatalf("got %s", got)
	}
	if got := AssetName("windows", "amd64"); got != "terma_Windows_x86_64.zip" {
		t.Fatalf("got %s", got)
	}
	rel := &Release{TagName: "v1.2.3", Assets: []Asset{{Name: "checksums.txt"}, {Name: "terma_Linux_arm64.tar.gz"}}}
	if _, _, _, err := PickAsset(rel, "linux", "arm64"); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("a release without %s = %v, want ErrUnsigned", SignatureName, err)
	}
	rel.Assets = append(rel.Assets, Asset{Name: SignatureName})
	if _, _, _, err := PickAsset(rel, "linux", "amd64"); err == nil {
		t.Fatal("expected a missing-asset error")
	}
	a, s, sig, err := PickAsset(rel, "linux", "arm64")
	if err != nil || a.Name != "terma_Linux_arm64.tar.gz" || s.Name != "checksums.txt" || sig.Name != SignatureName {
		t.Fatalf("unexpected pick: %v %v %v", a, s, err)
	}
	if rel.Version() != "1.2.3" {
		t.Fatal("version should strip the v")
	}
}

func TestParseChecksums(t *testing.T) {
	t.Parallel()
	sums := ParseChecksums(strings.NewReader("ABCD  terma_Linux_x86_64.tar.gz\nef01  terma_Darwin_arm64.tar.gz\nbad line\n"))
	if sums["terma_Linux_x86_64.tar.gz"] != "abcd" || sums["terma_Darwin_arm64.tar.gz"] != "ef01" || len(sums) != 2 {
		t.Fatalf("unexpected: %v", sums)
	}
}

func archiveWith(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func zipWith(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	_ = zw.Close()
	return buf.Bytes()
}

func TestApplyVerifiesChecksumAndSwapsBinary(t *testing.T) {
	t.Parallel()
	newBinary := []byte("#!/bin/sh\necho new\n")
	archive := archiveWith(t, "terma", newBinary)
	exeName := "terma"
	if runtime.GOOS == "windows" {
		archive = zipWith(t, "terma_Windows/terma.exe", newBinary)
		exeName = "terma.exe"
	}
	sum := sha256.Sum256(archive)
	assetName := AssetName(runtime.GOOS, runtime.GOARCH)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + assetName + "\n")

	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+Repo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		host := "http://" + r.Host
		_, _ = w.Write([]byte(`[{"tag_name":"v1.0.9","assets":[{"name":"checksums.txt","browser_download_url":"` + host + `/sums"},{"name":"` + SignatureName + `","browser_download_url":"` + host + `/sig"},{"name":"` + assetName + `","browser_download_url":"` + host + `/archive","size":` + "123" + `}]}]`))
	})
	mux.HandleFunc("/sums", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(sums) })
	mux.HandleFunc("/sig", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(testSign("v1.0.9", sums)) })
	// Signed by someone else: the checksums are right, and the release is still refused.
	other, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("/forged", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(Sign(otherPriv, "v1.0.9", sums)) })
	// An earlier release's signed files, published again under this tag.
	mux.HandleFunc("/republished", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(testSign("v1.0.8", sums)) })
	mux.HandleFunc("/archive", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archive) })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	exe := filepath.Join(t.TempDir(), exeName)
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &Client{HTTP: srv.Client(), BaseURL: srv.URL, Version: "1.0.0", ReleaseKeys: testKeys()}
	rel, err := c.Latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !Newer("1.0.0", rel.TagName) {
		t.Fatal("expected a newer release")
	}
	// Before anything else: a forged signature, a signature from a key this terma does not
	// trust, and no signature asset at all are each refused, the binary untouched.
	signed := rel.Assets[1].URL
	rel.Assets[1].URL = srv.URL + "/forged"
	if _, err := c.Apply(context.Background(), rel, exe, nil); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("a release signed by another key: %v, want ErrUnsigned", err)
	}
	rel.Assets[1].URL = srv.URL + "/republished"
	if _, err := c.Apply(context.Background(), rel, exe, nil); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("an earlier release's files under this tag: %v, want ErrUnsigned", err)
	}
	rel.Assets[1].URL = signed
	untrusting := &Client{HTTP: srv.Client(), BaseURL: srv.URL, Version: "1.0.0", ReleaseKeys: []ed25519.PublicKey{other}}
	if _, err := untrusting.Apply(context.Background(), rel, exe, nil); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("a release signed by a key this terma does not trust: %v, want ErrUnsigned", err)
	}
	unsigned := &Release{TagName: rel.TagName, Assets: rel.Assets[:1:1]}
	unsigned.Assets = append(unsigned.Assets, rel.Assets[2])
	if _, err := c.Apply(context.Background(), unsigned, exe, nil); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("a release without a signature: %v, want ErrUnsigned", err)
	}
	if data, _ := os.ReadFile(exe); string(data) != "old" {
		t.Fatalf("a refused release replaced the binary: %q", data)
	}
	got, err := c.Apply(context.Background(), rel, exe, nil)
	if err != nil || got != "1.0.9" {
		t.Fatalf("apply: %v (%s)", err, got)
	}
	data, _ := os.ReadFile(exe)
	if !bytes.Equal(data, newBinary) {
		t.Fatalf("binary not replaced: %q", data)
	}
	info, _ := os.Stat(exe)
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		t.Fatal("replacement lost the executable bit")
	}

	// A tampered archive is refused.
	mux.HandleFunc("/archive2", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("tampered")) })
	rel.Assets[2].URL = srv.URL + "/archive2"
	if _, err := c.Apply(context.Background(), rel, exe, nil); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected a checksum error, got %v", err)
	}
	if data, _ := os.ReadFile(exe); !bytes.Equal(data, newBinary) {
		t.Fatal("a refused update must leave the binary untouched")
	}
}

// Windows's release archive is a zip holding terma.exe; a zip without it is refused.
func TestExtractBinaryReadsWindowsZip(t *testing.T) {
	t.Parallel()
	got, err := extractBinaryFor("windows", zipWith(t, "terma_Windows_x86_64/terma.exe", []byte("exe")))
	if err != nil || string(got) != "exe" {
		t.Fatalf("extract: %q, %v", got, err)
	}
	if _, err := extractBinaryFor("windows", zipWith(t, "README.md", []byte("x"))); err == nil {
		t.Fatal("a zip without terma.exe was accepted")
	}
}

// On Windows the old executable steps aside to .old (replacing a previous one) first.
func TestSwapExecutableMovesTheRunningOneAsideOnWindows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	exe, next := filepath.Join(dir, "terma.exe"), filepath.Join(dir, ".terma-update-1")
	_ = os.WriteFile(exe, []byte("old"), 0o755)
	_ = os.WriteFile(exe+".old", []byte("older"), 0o755)
	_ = os.WriteFile(next, []byte("new"), 0o755)
	if err := swapExecutable("windows", next, exe); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(exe); string(data) != "new" {
		t.Fatalf("terma.exe holds %q, want the new build", data)
	}
	if data, _ := os.ReadFile(exe + ".old"); string(data) != "old" {
		t.Fatalf("terma.exe.old holds %q, want the build that was running", data)
	}
}

func TestNoticeUsesCache(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+Repo+"/releases", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode([]Release{{TagName: "v1.0.1", Assets: builtAssets()}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), BaseURL: srv.URL, Version: "1.0.0"}
	if msg := noticeOf(c, context.Background(), dir, "1.0.0"); !strings.Contains(msg, "1.0.1") {
		t.Fatalf("expected a notice, got %q", msg)
	}
	if msg := noticeOf(c, context.Background(), dir, "1.0.0"); !strings.Contains(msg, "1.0.1") || calls != 1 {
		t.Fatalf("second notice should come from the cache (calls=%d): %q", calls, msg)
	}
	if msg := noticeOf(c, context.Background(), dir, "1.0.1"); msg != "" {
		t.Fatalf("up to date should be silent, got %q", msg)
	}
}

// A local build never looks up the latest release: it can never be out of date.
func TestNoticeAsksNothingForABuildThatIsNotARelease(t *testing.T) {
	t.Parallel()
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+Repo+"/releases", func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`[{"tag_name":"v2.0.0","assets":[]}]`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), BaseURL: srv.URL}
	for _, version := range []string{"dev", "", "1.2.3-next", "v1.2.3-next"} {
		if msg := noticeOf(c, context.Background(), t.TempDir(), version); msg != "" {
			t.Errorf("%q: got a notice: %q", version, msg)
		}
	}
	if calls != 0 {
		t.Fatalf("a build outside the release sequence made %d request(s)", calls)
	}
}

// terma 0.3 updates only to a later 0.3 release: GitHub's latest may be 0.4.0, which is not
// compatible with it, and a release of 0.3 published after it is still the one installed.
func TestLatestStaysInTheRunningLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, version string
		releases      []Release
		want          string
	}{
		{"a patch after a later line", "0.3.3", []Release{
			{TagName: "v0.3.5", Draft: true},
			{TagName: "v0.3.5-rc1", Prerelease: true},
			{TagName: "v0.4.0"},
			{TagName: "v0.3.4"},
			{TagName: "v1.0.0"},
			{TagName: "v0.3.3"},
			{TagName: "v0.3.2"},
		}, "0.3.4"},
		{"only a later line newer", "0.3.3", []Release{{TagName: "v0.4.1"}, {TagName: "v0.4.0"}, {TagName: "v0.3.3"}}, "0.3.3"},
		{"a source build of the line", "0.3.2-4-g66fcba1", []Release{{TagName: "v0.4.0"}, {TagName: "v0.3.3"}}, "0.3.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/"+Repo+"/releases" {
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
				_ = json.NewEncoder(w).Encode(tc.releases)
			}))
			t.Cleanup(srv.Close)
			c := &Client{HTTP: srv.Client(), BaseURL: srv.URL, Version: tc.version}
			rel, err := c.Latest(context.Background())
			if err != nil || rel.Version() != tc.want {
				t.Fatalf("Latest = %+v, %v; want %s", rel, err, tc.want)
			}
		})
	}
}

// The line's newest release is found however many releases of later lines came since: the
// list is read a page at a time until one holds a release of the line.
func TestLatestPagesPastLaterLines(t *testing.T) {
	t.Parallel()
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		var releases []Release
		switch r.URL.Query().Get("page") {
		case "1":
			for i := range releasesPerPage {
				releases = append(releases, Release{TagName: fmt.Sprintf("v0.4.%d", releasesPerPage-i)})
			}
		case "2":
			releases = []Release{{TagName: "v0.4.0"}, {TagName: "v0.3.4"}, {TagName: "v0.3.3"}}
		default:
			t.Errorf("read page %s", r.URL.Query().Get("page"))
		}
		_ = json.NewEncoder(w).Encode(releases)
	}))
	t.Cleanup(srv.Close)
	c := &Client{HTTP: srv.Client(), BaseURL: srv.URL, Version: "0.3.3"}
	if rel, err := c.Latest(context.Background()); err != nil || rel.Version() != "0.3.4" || pages != 2 {
		t.Fatalf("Latest = %+v, %v after %d pages; want 0.3.4 from the second", rel, err, pages)
	}
}

// With no release of its line listed, or no line to name, there is nothing to install.
func TestLatestWithoutAReleaseOfTheLine(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]Release{{TagName: "v0.4.0"}, {TagName: "v0.2.9"}})
	}))
	t.Cleanup(srv.Close)
	for _, version := range []string{"0.3.3", "dev"} {
		c := &Client{HTTP: srv.Client(), BaseURL: srv.URL, Version: version}
		if rel, err := c.Latest(context.Background()); rel != nil || err == nil {
			t.Errorf("%s: Latest = %+v, %v; want no release", version, rel, err)
		}
	}
}

// The release a look's pages showed is installed only if the API says it is a stable release
// of the line.
func TestReleaseOfRefusesAnotherLine(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(Release{TagName: "v0.4.0"})
	}))
	t.Cleanup(srv.Close)
	c := &Client{HTTP: srv.Client(), BaseURL: srv.URL, Version: "0.3.3"}
	if rel, err := c.releaseOf(context.Background(), "0.3.4"); rel != nil || err == nil {
		t.Fatalf("releaseOf = %+v, %v; want refused", rel, err)
	}
}

func TestLines(t *testing.T) {
	t.Parallel()
	for version, want := range map[string]string{"0.3.3": "0.3", "v0.3.3": "0.3", "1.12.0-rc1": "1.12", "0.3.2-4-g66fcba1": "0.3", "dev": "", "": ""} {
		if got := Line(version); got != want {
			t.Errorf("Line(%q) = %q, want %q", version, got, want)
		}
	}
	for candidate, want := range map[string]bool{"v0.3.4": true, "0.3.0": true, "v0.4.0": false, "v1.3.0": false, "v0.3.5-rc1": false, "v0.30.0": false, "nightly": false} {
		if got := InLine("0.3", candidate); got != want {
			t.Errorf("InLine(0.3, %q) = %v, want %v", candidate, got, want)
		}
	}
	if InLine("", "v0.3.4") {
		t.Error("a build with no line has a release in it")
	}
	if got := npmSpec("0.3.3"); got != "@miradorlabs/terma@~0.3" {
		t.Errorf("npmSpec(0.3.3) = %q", got)
	}
}

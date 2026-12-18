package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAntigravityReleasesPaginationAndCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.RequestURI() {
		case "/repos/" + antigravityRepo + "/releases?per_page=100":
			w.Header().Set("Link", fmt.Sprintf(`<http://%s/repos/%s/releases?per_page=100&page=2>; rel="next"`, r.Host, antigravityRepo))
			_, _ = w.Write([]byte(`[
				{"tag_name":"1.7.0","draft":true,"prerelease":false},
				{"tag_name":"1.6.0","draft":false,"prerelease":false}
			]`))
		case "/repos/" + antigravityRepo + "/releases?per_page=100&page=2":
			_, _ = w.Write([]byte(`[
				{"tag_name":"v1.5.32","draft":false,"prerelease":false},
				{"tag_name":"1.6.1-rc.1","draft":false,"prerelease":true}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	savedAPI := antigravityAPIBase
	savedOnce := &antigravityReleasesOnce
	savedList, savedErr := antigravityReleasesList, antigravityReleasesErr
	antigravityAPIBase = srv.URL
	*savedOnce = sync.Once{}
	antigravityReleasesList, antigravityReleasesErr = nil, nil
	t.Cleanup(func() {
		antigravityAPIBase = savedAPI
		antigravityReleasesOnce = sync.Once{}
		antigravityReleasesList, antigravityReleasesErr = savedList, savedErr
	})

	want := []string{"1.5.32", "1.6.0"}
	got, err := antigravityReleases()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("first antigravityReleases() = %v, %v; want %v", got, err, want)
	}
	got[0] = "mutated"
	got2, err := antigravityReleases()
	if err != nil || !reflect.DeepEqual(got2, want) {
		t.Fatalf("second antigravityReleases() = %v, %v; want %v", got2, err, want)
	}
	if n := hits.Load(); n != 2 {
		t.Errorf("GitHub API requests = %d, want 2 (cached across calls)", n)
	}
}

func TestEnsureAntigravityVPrefixFallback(t *testing.T) {
	asset, err := antigravityAsset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	payload := []byte("#!/bin/sh\necho 1.6.0\n")
	if err := tw.WriteHeader(&tar.Header{Name: "antigravity", Mode: 0o755, Size: int64(len(payload)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	archive := buf.Bytes()

	var requested []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = append(requested, r.URL.Path)
		if r.URL.Path == "/"+antigravityRepo+"/releases/download/v9.9.9/"+asset {
			_, _ = w.Write(archive)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	savedBase := antigravityDownloadBase
	antigravityDownloadBase = srv.URL
	t.Cleanup(func() { antigravityDownloadBase = savedBase })
	t.Setenv("TERMA_E2E_VERSIONS_DIR", t.TempDir())

	path, err := ensureAntigravity("9.9.9")
	if err != nil {
		t.Fatalf("ensureAntigravity: %v", err)
	}
	if filepath.Base(path) != "agy" {
		t.Errorf("extracted path = %q, want base agy", path)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, payload) {
		t.Errorf("extracted bytes = %q, %v", data, err)
	}
	wantReq := []string{
		"/" + antigravityRepo + "/releases/download/9.9.9/" + asset,
		"/" + antigravityRepo + "/releases/download/v9.9.9/" + asset,
	}
	if !reflect.DeepEqual(requested, wantReq) {
		t.Errorf("requested = %v, want %v", requested, wantReq)
	}
}

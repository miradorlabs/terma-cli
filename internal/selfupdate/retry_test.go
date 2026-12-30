package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func relayUpdating(srv *httptest.Server, started os.FileInfo) *Client {
	return &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
}

func ageAttempt(stateDir string, by time.Duration) {
	cache := LoadCache(stateDir)
	cache.AttemptAt = cache.AttemptAt.Add(-by)
	SaveCache(stateDir, cache)
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
}

func TestACutDownloadIsTriedAgainWithinTheHour(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)
	github := publishing{duringArchive: func(*http.Request) { panic(http.ErrAbortHandler) }}
	srv := github.serve(t, "v1.0.1", true)
	configDir, stateDir := t.TempDir(), t.TempDir()
	exe, started := oldBinary(t)
	if o := relayUpdating(srv, started).Auto(context.Background(), configDir, stateDir, exe, nil); o.Err == nil {
		t.Fatalf("Auto = %+v, want the cut download reported", o)
	}
	github.change(func(p *publishing) { p.duringArchive = nil })
	if o := relayUpdating(srv, started).Auto(context.Background(), configDir, stateDir, exe, nil); o.Installed != "" {
		t.Fatalf("Auto = %+v, want no new try at once", o)
	}
	ageAttempt(stateDir, RetryInterval+time.Second)
	if o := relayUpdating(srv, started).Auto(context.Background(), configDir, stateDir, exe, nil); o.Installed != "1.0.1" {
		t.Fatalf("Auto = %+v %v after the cut download, want 1.0.1 installed", o, RetryInterval)
	}
}

func TestAnUpdateItsProcessWasKilledDuringIsTriedAgainWithinTheHour(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)
	configDir, stateDir := t.TempDir(), t.TempDir()
	var whenKilled atomic.Value
	github := publishing{duringArchive: func(*http.Request) {
		cache, _ := os.ReadFile(statePath(stateDir, cacheFile))
		whenKilled.Store(cache)
		panic(http.ErrAbortHandler)
	}}
	srv := github.serve(t, "v1.0.1", true)
	exe, started := oldBinary(t)
	killed := func() {
		relayUpdating(srv, started).Auto(context.Background(), configDir, stateDir, exe, nil)
		if err := os.WriteFile(statePath(stateDir, cacheFile), whenKilled.Load().([]byte), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	killed()
	if cache := LoadCache(stateDir); !cache.held("1.0.1", "1.0.0", cache.AttemptAt.Add(RetryInterval-time.Second)) {
		t.Fatalf("a killed update is tried again at once: %+v", cache)
	}
	ageAttempt(stateDir, RetryInterval+time.Second)
	killed()
	if cache := LoadCache(stateDir); !cache.held("1.0.1", "1.0.0", cache.AttemptAt.Add(RetryInterval+time.Second)) {
		t.Fatalf("an update killed twice does not wait longer: %+v", cache)
	}
	github.change(func(p *publishing) { p.duringArchive = nil })
	ageAttempt(stateDir, 2*RetryInterval+time.Second)
	if o := relayUpdating(srv, started).Auto(context.Background(), configDir, stateDir, exe, nil); o.Installed != "1.0.1" {
		t.Fatalf("Auto = %+v, want 1.0.1 installed", o)
	}
}

func TestARefusedReleaseKeepsTheLongWait(t *testing.T) {
	t.Parallel()
	skipOnWindows(t)
	github := publishing{}
	srv := github.serve(t, "v1.0.1", true)
	stateDir := t.TempDir()
	exe, started := oldBinary(t)
	c := relayUpdating(srv, started)
	c.ReleaseKeys = nil
	if o := c.Auto(context.Background(), t.TempDir(), stateDir, exe, nil); !errors.Is(o.Err, ErrUnsigned) {
		t.Fatalf("Auto = %+v, want ErrUnsigned", o)
	}
	if cache := LoadCache(stateDir); !cache.held("1.0.1", "1.0.0", cache.AttemptAt.Add(AttemptInterval-time.Second)) {
		t.Fatalf("a release with a refused signature is tried again early: %+v", cache)
	}
	for _, err := range []error{
		(&Client{}).checkDownloadOrigin("https://example.com/terma"),
		errors.New("checksum mismatch for terma"),
		fmt.Errorf("release v1.0.1: %w", ErrUnsigned),
		errDoesNotRun,
	} {
		if retrySoon(err) {
			t.Errorf("%v is retried soon", err)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type drip struct {
	ctx   context.Context
	data  *bytes.Reader
	chunk int
	every time.Duration
}

func (d *drip) Read(p []byte) (int, error) {
	select {
	case <-d.ctx.Done():
		return 0, d.ctx.Err()
	case <-time.After(d.every):
	}
	return d.data.Read(p[:min(len(p), d.chunk)])
}

func (d *drip) Close() error { return nil }

func dripping(size, chunk int, every time.Duration) *Client {
	body := bytes.Repeat([]byte("x"), size)
	return &Client{Version: "1.0.0", HTTP: &http.Client{Timeout: 30 * time.Second, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Request: r, ContentLength: int64(size),
			Body: &drip{ctx: r.Context(), data: bytes.NewReader(body), chunk: chunk, every: every}}, nil
	})}}
}

func TestASlowDownloadThatKeepsMovingFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		data, err := dripping(300<<10, 1<<10, time.Second).get(context.Background(), "https://github.com/terma")
		if err != nil || len(data) != 300<<10 {
			t.Fatalf("after %v: %d bytes, %v", time.Since(start), len(data), err)
		}
	})
}

func TestADownloadThatStopsMovingIsGivenUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := dripping(300<<10, 1<<10, time.Hour).get(context.Background(), "https://github.com/terma")
		if err == nil || !retrySoon(err) || time.Since(start) != downloadStall {
			t.Fatalf("after %v: %v, want it given up after %v and retried soon", time.Since(start), err, downloadStall)
		}
		start = time.Now()
		_, err = dripping(300<<10, 1, downloadStall-time.Second).get(context.Background(), "https://github.com/terma")
		if err == nil || time.Since(start) != downloadLimit {
			t.Fatalf("after %v: %v, want a trickle given up after %v", time.Since(start), err, downloadLimit)
		}
	})
}

func TestAReleaseThatDoesNotRunIsNotInstalled(t *testing.T) {
	skipOnWindows(t)
	t.Setenv("TERMA_API_URL", "https://api.example.com")
	mark := filepath.Join(t.TempDir(), "home")
	for name, tc := range map[string]struct {
		binary   string
		installs bool
	}{
		"runs":                      {"#!/bin/sh\necho 'terma 1.0.1'\n", true},
		"another platform's":        {"\x00not a program", false},
		"crashes":                   {"#!/bin/sh\nexit 3\n", false},
		"another version":           {"#!/bin/sh\necho 'terma 1.0.0'\n", false},
		"away from the user's home": {"#!/bin/sh\necho \"$HOME ${TERMA_API_URL-unset}\" > " + mark + "\necho 'terma 1.0.1'\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			github := publishing{binary: []byte(tc.binary)}
			srv := github.serve(t, "v1.0.1", true)
			stateDir := t.TempDir()
			exe, started := oldBinary(t)
			o := relayUpdating(srv, started).Auto(context.Background(), t.TempDir(), stateDir, exe, nil)
			if tc.installs {
				if o.Installed != "1.0.1" || installedAt(t, exe) != tc.binary {
					t.Fatalf("Auto = %+v, want 1.0.1 installed", o)
				}
				return
			}
			if !errors.Is(o.Err, errDoesNotRun) || installedAt(t, exe) != "old binary" {
				t.Fatalf("Auto = %+v, terma is %q; want the release refused and terma kept", o, installedAt(t, exe))
			}
			if left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".terma-update-*")); len(left) != 0 {
				t.Fatalf("left behind: %v", left)
			}
			if cache := LoadCache(stateDir); !cache.held("1.0.1", "1.0.0", cache.AttemptAt.Add(AttemptInterval-time.Second)) {
				t.Fatalf("a release that does not run is tried again early: %+v", cache)
			}
		})
	}
	home, err := os.ReadFile(mark)
	if err != nil {
		t.Fatal(err)
	}
	if got, api, _ := strings.Cut(strings.TrimSpace(string(home)), " "); got == os.Getenv("HOME") || api != "unset" {
		t.Fatalf("the check ran with HOME %q and TERMA_API_URL %q", got, api)
	}
}

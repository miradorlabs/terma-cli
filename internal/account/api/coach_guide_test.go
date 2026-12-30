package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGetCoachGuide(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/coach/guide" || r.Header.Values(projectHeader) != nil || r.Header.Get("Authorization") != "Bearer "+liveCredential().AccessToken {
			t.Errorf("unexpected guide request: %s %s, project header present = %v", r.Method, r.URL.Path, r.Header.Values(projectHeader) != nil)
		}
		w.Header().Set("ETag", `"new"`)
		switch r.Header.Get("If-None-Match") {
		case `"old"`:
			_, _ = io.WriteString(w, `{"guide_id":"guide","format_major":1,"version":4,"body":"example"}`)
		case `"new"`:
			w.WriteHeader(http.StatusNotModified)
		case "":
			if r.Header.Values("If-None-Match") != nil {
				t.Error("sent an empty conditional header")
			}
			_, _ = io.WriteString(w, `{"etag":"body-tag"}`)
		default:
			t.Error("wrong conditional header")
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL, liveCredential(), "")
	g, unchanged, err := c.GetCoachGuide(t.Context(), `"old"`)
	want := CoachGuide{GuideID: "guide", FormatMajor: 1, Version: 4, Body: "example", ETag: `"new"`}
	if err != nil || unchanged || g != want {
		t.Fatalf("guide = %+v, unchanged = %v, err = %v", g, unchanged, err)
	}
	if _, unchanged, err := c.GetCoachGuide(t.Context(), g.ETag); err != nil || !unchanged {
		t.Fatalf("304 unchanged = %v, err = %v", unchanged, err)
	}
	if g, _, err := c.GetCoachGuide(t.Context(), ""); err != nil || g.ETag != "body-tag" {
		t.Fatalf("body ETag = %q, err = %v", g.ETag, err)
	}
}

func TestNotModifiedRequiresConditionalGet(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL, liveCredential(), "")
	var out CoachGuide
	if err := c.Get(t.Context(), "/v1/coach/guide", nil, &out); err == nil {
		t.Error("unconditional GET accepted 304")
	}
	if _, err := c.do(t.Context(), dataHost, http.MethodPut, "/item", nil, http.Header{"If-None-Match": []string{"*"}}, nil, &out); err == nil {
		t.Error("conditional PUT accepted 304")
	}
	if _, notModified, err := c.GetCoachGuide(t.Context(), `"cached"`); err != nil || !notModified {
		t.Fatalf("conditional GET: notModified = %v, err = %v", notModified, err)
	}
}

func TestGetCoachGuideRefusals(t *testing.T) {
	t.Parallel()
	for _, status := range []int{404, 501, 401, 403, 429} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(status)
			}))
			defer srv.Close()
			cred := liveCredential()
			cred.RefreshToken = ""
			c := newTestClient(t, srv.URL, cred, "")
			_, _, err := c.GetCoachGuide(t.Context(), "")
			e, ok := errors.AsType[*Error](err)
			if !ok || e.StatusCode != status || status == http.StatusTooManyRequests && e.RetryAfter != 7*time.Second {
				t.Fatalf("status %d: %v", status, err)
			}
		})
	}
}

func TestGetCoachGuideBoundsTheWholeResponse(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size := maxCoachGuideResponse
		if r.Header.Values("If-None-Match") != nil {
			size++
		}
		_, _ = io.WriteString(w, strings.Repeat(" ", size-2)+"{}")
	}))
	defer srv.Close()
	c := newTestClient(t, srv.URL, liveCredential(), "")
	if _, _, err := c.GetCoachGuide(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.GetCoachGuide(t.Context(), "old"); err == nil || err.Error() != "response too large" {
		t.Fatalf("oversize: %v", err)
	}
}

func TestGetCoachGuideRefusesServerKeys(t *testing.T) {
	c := &Client{apiKey: "fixture"}
	if _, _, err := c.GetCoachGuide(t.Context(), ""); err == nil {
		t.Fatal("accepted a server key")
	}
}

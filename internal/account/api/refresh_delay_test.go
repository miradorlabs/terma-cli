package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestRetryAfterSurvivesTheTransitionToRecovery(t *testing.T) {
	for _, status := range []int{429, 503} {
		for _, seconds := range []int{5, 420} {
			t.Run(http.StatusText(status)+"/"+strconv.Itoa(seconds), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					cred := expiredPair()
					cred.RefreshInDoubtSince = time.Now().Add(-47 * time.Second)
					srv := newRotationServer()
					var paths []string
					c := startProcess(t, signedInDir(t, cred), roundTripFunc(func(r *http.Request) (*http.Response, error) {
						paths = append(paths, r.URL.Path)
						if len(paths) > 1 {
							return (&faultyTransport{srv: srv}).RoundTrip(r)
						}
						httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
						if _, err := io.ReadAll(r.Body); err != nil {
							return nil, err
						}
						a := httptest.NewRecorder()
						a.Header().Set("Retry-After", strconv.Itoa(seconds))
						a.WriteHeader(status)
						return a.Result(), nil
					}))
					before := time.Now()
					requireUnavailable(t, c.Refresh(t.Context()))
					if time.Since(before) > 0 {
						t.Fatal("waited under the refresh lock")
					}
					time.Sleep(time.Duration(seconds)*time.Second - time.Millisecond)
					requireUnavailable(t, c.Refresh(t.Context()))
					if len(paths) != 1 || paths[0] != tokenPath {
						t.Fatalf("sent %v before Retry-After", paths)
					}
					time.Sleep(time.Millisecond)
					if err := c.Refresh(t.Context()); err != nil {
						t.Fatal(err)
					}
					if len(paths) != 2 || paths[1] != recoverPath {
						t.Fatalf("sent %v, want recovery after the delay", paths)
					}
					requireRecovered(t, srv, c)
				})
			})
		}
	}
}

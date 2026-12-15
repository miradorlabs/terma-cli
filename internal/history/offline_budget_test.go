package history

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestOfflineBudgetAlsoBoundsFastIngestRetries(t *testing.T) {
	for _, limit := range []time.Duration{0, time.Second, 5 * time.Second, 2 * time.Minute} {
		t.Run(limit.String(), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusNetworkAuthenticationRequired)
			}))
			defer srv.Close()
			clock := newFakeWireClock()
			tr := &Transport{HTTP: srv.Client(), BytesPerSec: 1 << 30, OfflineWait: limit, OfflineWaitSet: true, Now: clock.Now, Sleep: clock.Sleep, Rand: func() float64 { return 1 }}
			err := tr.NewRoutePacer().Send(t.Context(), SendRequest{Endpoint: srv.URL, ServerKey: "test", Body: []byte("x")})
			waits := clock.take()
			if failure, ok := errors.AsType[*TransientError](err); !ok || failure.strike || sumDurations(waits) != limit || int(calls.Load()) != len(waits)+1 {
				t.Fatalf("err=%v attempts=%d sleeps=%v, want total %v", err, calls.Load(), waits, limit)
			}
		})
	}
}

func TestOfflineRecoveryPreservesServerRetriesAndResetsOfflineBackoff(t *testing.T) {
	var requests atomic.Int32
	statuses := []int{511, 511, 511, 511, 511, 502, 511, 502, 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(statuses[min(int(requests.Add(1)-1), len(statuses)-1)])
	}))
	defer srv.Close()
	clock := newFakeWireClock()
	tr := &Transport{HTTP: srv.Client(), BytesPerSec: 1 << 30, OfflineWait: time.Minute, Now: clock.Now, Sleep: clock.Sleep, Rand: func() float64 { return 0 }}
	err := tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ServerKey: "test", Body: []byte("x")})
	want := []time.Duration{1, 2, 4, 8, 16, 1, 1, 2}
	for i := range want {
		want[i] *= time.Second
	}
	if waits := clock.take(); err != nil || !slices.Equal(waits, want) || requests.Load() != int32(len(statuses)) {
		t.Errorf("err=%v requests=%d sleeps=%v, want %v", err, requests.Load(), waits, want)
	}
}

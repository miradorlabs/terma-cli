package relay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

type fakeCloud struct {
	mu     sync.Mutex
	answer func(body string) (int, error)
	header http.Header
	got    map[string]int
	bodies []string
}

func (c *fakeCloud) posts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.bodies)
}

func (c *fakeCloud) tries(word string) (n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range c.bodies {
		if strings.Contains(b, word) {
			n++
		}
	}
	return n
}

func (c *fakeCloud) RoundTrip(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies = append(c.bodies, string(body))
	code, err := c.answer(string(body))
	if err != nil {
		return nil, err
	}
	if code == http.StatusOK {
		for _, word := range strings.FieldsFunc(string(body), func(r rune) bool { return r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
			c.got[word]++
		}
	}
	return &http.Response{StatusCode: code, Header: c.header.Clone(), Body: io.NopCloser(bytes.NewReader(nil)), Request: req}, nil
}

func (c *fakeCloud) set(answer func(string) (int, error)) {
	c.mu.Lock()
	c.answer = answer
	c.mu.Unlock()
}

func (c *fakeCloud) missing(names []string) (missing []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range names {
		if c.got[n] == 0 {
			missing = append(missing, n)
		}
	}
	return missing
}

func always(code int) func(string) (int, error) {
	return func(string) (int, error) { return code, nil }
}

type queueLayout struct {
	name string
	put  func(o outbox, e entry, body []byte) error
	send func(r *Relay, p *part)
	opts func(*Options)
}

var queueLayouts = []queueLayout{
	{"routed", func(o outbox, e entry, body []byte) error {
		return o.putProject(projectRoute{accountA, "enr_a", "claude-code"}, Queued{Enrollment: "enr_a", Project: "proj_a", Account: accountA, Kind: "repository"}, e, body)
	}, func(r *Relay, p *part) {
		r.enqueueProject(Queued{Enrollment: "enr_a", Project: "proj_a", Account: accountA, Kind: "repository"}, "claude-code", p)
	}, func(opts *Options) {
		opts.SignIn = &testSignIn{account: accountA}
		opts.Router = &stubRouter{active: true, resolveFn: func(_, _, account string) (Policy, error) {
			return Policy{Endpoint: "https://otlp.invalid", Account: account, IncludePrompts: true, IncludeToolContent: true}, nil
		}}
	}},
	{"pre-routing", func(o outbox, e entry, body []byte) error {
		return o.put(route{account: accountA, project: "p1", tool: "claude-code", repo: noRepo}, config.Repository{}, e, body)
	}, func(r *Relay, p *part) {
		r.enqueue(claim.Claim{ProjectID: "p1", Tool: "claude-code"}, p, time.Now())
	}, func(opts *Options) {
		opts.SignIn = &testSignIn{account: accountA}
		opts.Resolve = func(claim.Claim) (Policy, error) {
			return Policy{Endpoint: "https://otlp.invalid", Account: accountA, IncludePrompts: true, IncludeToolContent: true}, nil
		}
	}},
}

func inEveryQueue(t *testing.T, test func(t *testing.T, cloud *fakeCloud, queue func(names ...string), start func() (func(string), func()), dir string)) {
	for _, layout := range queueLayouts {
		t.Run(layout.name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				cloud := &fakeCloud{got: map[string]int{}}
				queue := func(names ...string) {
					t.Helper()
					for _, name := range names {
						body, err := proto.Marshal(oneSessionLog("s1", name))
						if err == nil {
							err = layout.put(outbox{dir: dir}, newEntry(time.Now(), Logs, 1), body)
						}
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				start := func() (func(string), func()) {
					opts := Options{Dir: dir, Token: token, HTTP: &http.Client{Transport: cloud}, Grace: time.Second}
					layout.opts(&opts)
					r := newRelay(opts)
					ctx, cancel := context.WithCancel(t.Context())
					done := make(chan struct{})
					go func() { r.Run(ctx); close(done) }()
					return func(name string) {
						r.deliverMu.Lock()
						defer r.deliverMu.Unlock()
						if name == "metric" {
							layout.send(r, &part{signal: Metrics, records: 1, account: accountA, msg: oneSessionMetric("s1", name)})
							return
						}
						layout.send(r, &part{signal: Logs, records: 1, account: accountA, msg: oneSessionLog("s1", name)})
					}, func() { cancel(); <-done }
				}
				test(t, cloud, queue, start, dir)
			})
		})
	}
}

func records(from, to int) (names []string) {
	for i := from; i < to; i++ {
		names = append(names, fmt.Sprintf("rec-%03d", i))
	}
	return names
}

func TestARecordTheServerKeepsRefusingDoesNotBlockTheOthers(t *testing.T) {
	for name, refusal := range map[string]func() (int, error){
		"500":              func() (int, error) { return http.StatusInternalServerError, nil },
		"404":              func() (int, error) { return http.StatusNotFound, nil },
		"connection reset": func() (int, error) { return 0, errors.New("connection reset by peer") },
	} {
		t.Run(name, func(t *testing.T) {
			inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), dir string) {
				cloud.answer = func(body string) (int, error) {
					if strings.Contains(body, "bad-") {
						return refusal()
					}
					return http.StatusOK, nil
				}
				good := records(0, 20)
				queue(good[:10]...)
				queue("bad-1", "bad-2")
				queue(good[10:]...)
				work, stop := start()
				defer stop()

				time.Sleep(10 * time.Minute)
				if missing := cloud.missing(good); len(missing) > 0 {
					t.Fatalf("%d good records still wait behind the refused ones: %v", len(missing), missing)
				}
				before := cloud.tries("bad-1")
				for range 48 * 4 {
					work("live")
					time.Sleep(15 * time.Minute)
				}
				if n := cloud.tries("bad-1") - before; n < 40 || n > 60 {
					t.Errorf("a refused record was tried %d times in two days, want about once an hour", n)
				}
				if n, dead := countFiles(t, dir), countFiles(t, filepath.Join(dir, deadDir)); n != 2 || dead != 0 {
					t.Fatalf("%d records kept and %d given up after two days of refusals, want both kept", n, dead)
				}
				cloud.set(always(http.StatusOK))
				time.Sleep(time.Hour + time.Minute)
				if missing := cloud.missing([]string{"bad-1", "bad-2"}); len(missing) > 0 || countFiles(t, dir) != 0 {
					t.Fatalf("never delivered: %v; %d files left", missing, countFiles(t, dir))
				}
			})
		})
	}
}

func TestARefusedRecordIsDiscardedWithoutWaitingForItsNextTry(t *testing.T) {
	for name, verdict := range map[string]stubRechecker{
		"the record may not be sent":  {entryFn: func(Queued) Rechecked { return Rechecked{Verdict: Discard} }},
		"the project may not be sent": {waits: true, waitRes: Rechecked{Verdict: Discard}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				cloud := &fakeCloud{got: map[string]int{}, answer: func(body string) (int, error) {
					if strings.Contains(body, "bad") {
						return http.StatusInternalServerError, nil
					}
					return http.StatusOK, nil
				}}
				routed := queueLayouts[0]
				for _, name := range []string{"bad", "good"} {
					if err := routed.put(outbox{dir: dir}, newEntry(time.Now(), Logs, 1), mustMarshal(t, oneSessionLog("s1", name))); err != nil {
						t.Fatal(err)
					}
				}
				opts := Options{Dir: dir, Token: token, HTTP: &http.Client{Transport: cloud}, Grace: time.Second}
				routed.opts(&opts)
				r := newRelay(opts)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() { r.Run(ctx); close(done) }()
				defer func() { cancel(); <-done }()
				time.Sleep(90 * time.Minute)
				if countFiles(t, dir) != 1 || len(cloud.missing([]string{"good"})) != 0 {
					t.Fatalf("%d files left, want the refused record alone", countFiles(t, dir))
				}
				router := opts.Router.(*stubRouter)
				router.mu.Lock()
				router.recheckFn = func(string, string) Rechecker { return verdict }
				router.mu.Unlock()
				posts := cloud.posts()
				r.OnStateChange("enr_a")
				time.Sleep(time.Minute)
				if countFiles(t, dir) != 0 || cloud.posts() != posts {
					t.Errorf("%d files left after %d more requests, want none and none", countFiles(t, dir), cloud.posts()-posts)
				}
			})
		})
	}
}

func TestARefusalNothingElseConfirmsIsTriedAgainSoon(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		refusals, metricTried, aside := 0, false, false
		cloud.answer = func(body string) (int, error) {
			if !strings.Contains(body, "rec-") {
				metricTried = true
				return http.StatusTooManyRequests, nil
			}
			if refusals++; refusals <= stuckAttempts {
				return http.StatusServiceUnavailable, nil
			}
			aside = metricTried
			return http.StatusOK, nil
		}
		queue(records(0, 1)...)
		work, stop := start()
		defer stop()
		work("metric")
		time.Sleep(10 * time.Minute)
		if missing := cloud.missing(records(0, 1)); len(missing) > 0 || !aside {
			t.Error("the metric did not get its turn, or the log still waits ten minutes after the server would take it, behind a rate-limited metric")
		}
	})
}

func TestNewerRefusalsDoNotPutOffAnOlderRecord(t *testing.T) {
	for name, tc := range map[string]struct{ age, within time.Duration }{
		"new":             {0, 10 * time.Minute},
		"about to expire": {maxOutboxAge - 4*time.Minute, 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) { olderRecordArrives(t, tc.age, tc.within) })
	}
}

func olderRecordArrives(t *testing.T, age, within time.Duration) {
	t.Helper()
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		queue(records(0, 1)...)
		time.Sleep(age)
		recovers := time.Now().Add(time.Minute)
		cloud.answer = func(body string) (int, error) {
			if strings.Contains(body, "rec-") && time.Now().After(recovers) {
				return http.StatusOK, nil
			}
			return http.StatusServiceUnavailable, nil
		}
		work, stop := start()
		defer stop()
		for range 64 {
			work("metric")
		}
		time.Sleep(within)
		if missing := cloud.missing(records(0, 1)); len(missing) > 0 {
			t.Error("the log did not arrive after the server would take it, behind refused metrics")
		}
	})
}

func TestAConfirmedRefusalStaysHourlyWhenNothingElseIsSent(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		bad := records(0, 1)[0]
		cloud.answer = func(body string) (int, error) {
			if strings.Contains(body, bad) {
				return http.StatusInternalServerError, nil
			}
			return http.StatusOK, nil
		}
		queue(records(0, 2)...)
		_, stop := start()
		defer stop()
		time.Sleep(30 * time.Minute)
		before := cloud.tries(bad)
		time.Sleep(6 * time.Hour)
		if n := cloud.tries(bad) - before; n < 5 || n > 7 {
			t.Errorf("%d tries in six quiet hours, want one an hour", n)
		}
	})
}

func TestAnOutageOfOneSignalOnlyDelaysThatSignal(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), dir string) {
		cloud.answer = func(body string) (int, error) {
			if strings.Contains(body, "rec-") {
				return http.StatusServiceUnavailable, nil
			}
			return http.StatusOK, nil
		}
		queue(records(0, 100)...)
		work, stop := start()
		defer stop()
		for range 8 * 4 {
			work("metric")
			time.Sleep(15 * time.Minute)
		}
		cloud.mu.Lock()
		n := cloud.got["metric"]
		cloud.mu.Unlock()
		if n != 8*4 {
			t.Fatalf("%d of %d metrics arrived while logs were refused", n, 8*4)
		}
		cloud.set(always(http.StatusOK))
		time.Sleep(5 * time.Minute)
		if missing := cloud.missing(records(0, 100)); len(missing) > 0 || countFiles(t, dir) != 0 {
			t.Fatalf("five minutes after recovery %d logs still wait, %d files left", len(missing), countFiles(t, dir))
		}
	})
}

func TestDeliveringOneSignalDoesNotSpeedUpTriesOfAnother(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		cloud.answer = func(body string) (int, error) {
			if strings.Contains(body, "rec-") {
				return http.StatusServiceUnavailable, nil
			}
			return http.StatusOK, nil
		}
		queue(records(0, 64)...)
		work, stop := start()
		defer stop()
		for range 360 {
			work("metric")
			time.Sleep(10 * time.Second)
		}
		if n := cloud.tries("rec-"); n > 60 {
			t.Errorf("%d requests with logs in an hour, want at most one a minute", n)
		}
	})
}

func TestARateLimitNeverCountsAgainstARecord(t *testing.T) {
	for name, header := range map[string]http.Header{"429": {}, "429 with a delay": {"Retry-After": {"90"}}} {
		t.Run(name, func(t *testing.T) {
			inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), dir string) {
				cloud.answer, cloud.header = always(http.StatusTooManyRequests), header
				queue(records(0, 30)...)
				_, stop := start()
				defer stop()
				time.Sleep(6 * time.Hour)
				limited := cloud.posts()
				if header.Get("Retry-After") != "" && limited > 6*3600/90+1 {
					t.Errorf("%d requests in six hours, more than one every 90 seconds", limited)
				}
				if most := 6 * 60; limited > most {
					t.Errorf("%d requests in six hours of rate limiting, want at most %d", limited, most)
				}
				cloud.set(always(http.StatusOK))
				time.Sleep(5 * time.Minute)
				if missing := cloud.missing(records(0, 30)); len(missing) > 0 || cloud.posts() != limited+1 {
					t.Fatalf("%d records missing after %d more requests, want all in one", len(missing), cloud.posts()-limited)
				}
			})
		})
	}
}

func TestALongOutageLosesNothing(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for name, outage := range map[string]func(string) (int, error){
		"503":             always(http.StatusServiceUnavailable),
		"404":             always(http.StatusNotFound),
		"offline":         func(string) (int, error) { return 0, errors.New("no route to host") },
		"half the server": func(string) (int, error) { return []int{http.StatusOK, http.StatusBadGateway}[rng.IntN(2)], nil },
	} {
		t.Run(name, func(t *testing.T) {
			inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), dir string) {
				cloud.answer = outage
				queue(records(0, 20)...)
				_, stop := start()
				time.Sleep(26 * time.Hour)
				stop()
				queue(records(20, 30)...)
				_, stop = start()
				defer stop()
				time.Sleep(2 * time.Hour)
				cloud.set(always(http.StatusOK))
				time.Sleep(5 * time.Minute)
				if missing := cloud.missing(records(0, 30)); len(missing) > 0 {
					t.Fatalf("%d of 30 records never arrived: %v", len(missing), missing)
				}
				if losses, err := ReadOutboxLosses(dir); err != nil || len(losses.Counts) != 0 || countFiles(t, dir) != 0 {
					t.Fatalf("losses %+v (%v), %d files left", losses, err, countFiles(t, dir))
				}
			})
		})
	}
}

func oneSessionMetric(session, name string) *metricspb.MetricsData {
	return &metricspb.MetricsData{ResourceMetrics: []*metricspb.ResourceMetrics{{
		Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kv("session.id", session)}},
		ScopeMetrics: []*metricspb.ScopeMetrics{{Metrics: []*metricspb.Metric{{
			Name: name, Data: &metricspb.Metric_Sum{Sum: &metricspb.Sum{DataPoints: []*metricspb.NumberDataPoint{{
				TimeUnixNano: uint64(time.Now().UnixNano()), Value: &metricspb.NumberDataPoint_AsInt{AsInt: 1},
			}}}},
		}}}},
	}}}
}

func TestRetryAfterTakesSecondsOrADate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		date := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(http.TimeFormat) }
		for v, want := range map[string]time.Duration{
			"90": 90 * time.Second, date(90 * time.Second): 90 * time.Second, date(-time.Minute): 0, "-5": 0, "-10000000000": 0, "": 0, "soon": 0,
			"99999999999": maxRetryAfter, date(1000 * time.Hour): maxRetryAfter,
		} {
			if got := retryAfter(v); got != want {
				t.Errorf("Retry-After %q waits %s, want %s", v, got, want)
			}
		}
	})
}

func TestTheOldestRecordIsTriedAgainWhileItsKindKeepsFailing(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		from := time.Now().Add(10 * time.Minute)
		cloud.answer = func(body string) (int, error) {
			if strings.Contains(body, "rec-000") && !strings.Contains(body, "rec-001") && time.Now().After(from) {
				return http.StatusOK, nil
			}
			return http.StatusInternalServerError, nil
		}
		queue(records(0, 100)...)
		_, stop := start()
		defer stop()
		time.Sleep(40 * time.Minute)
		if len(cloud.missing([]string{"rec-000"})) > 0 {
			t.Errorf("the oldest record, accepted for 30 minutes, was tried %d times and did not arrive", cloud.tries("rec-000"))
		}
	})
}

func TestAPolicyChangeReachesRecordsWhoseKindIsPaused(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		cloud := &fakeCloud{got: map[string]int{}, answer: func(body string) (int, error) {
			if strings.Contains(body, "rec-") {
				return http.StatusInternalServerError, nil
			}
			return http.StatusOK, nil
		}}
		routed := queueLayouts[0]
		for _, name := range records(0, 20) {
			if err := routed.put(outbox{dir: dir}, newEntry(time.Now(), Logs, 1), mustMarshal(t, oneSessionLog("s1", name))); err != nil {
				t.Fatal(err)
			}
		}
		opts := Options{Dir: dir, Token: token, HTTP: &http.Client{Transport: cloud}, Grace: time.Second}
		routed.opts(&opts)
		r := newRelay(opts)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { r.Run(ctx); close(done) }()
		defer func() { cancel(); <-done }()
		for range 30 {
			r.deliverMu.Lock()
			routed.send(r, &part{signal: Metrics, records: 1, account: accountA, msg: oneSessionMetric("s1", "metric")})
			r.deliverMu.Unlock()
			time.Sleep(10 * time.Second)
		}
		router := opts.Router.(*stubRouter)
		router.mu.Lock()
		router.recheckFn = func(string, string) Rechecker {
			return stubRechecker{entryFn: func(Queued) Rechecked { return Rechecked{Verdict: Discard} }}
		}
		router.mu.Unlock()
		posts := cloud.posts()
		r.OnStateChange("enr_a")
		time.Sleep(5 * time.Second)
		if countFiles(t, dir) != 0 || cloud.posts() != posts {
			t.Errorf("%d files left after %d more requests, want none and none", countFiles(t, dir), cloud.posts()-posts)
		}
	})
}

func TestRecordsAboutToExpireStayTogether(t *testing.T) {
	for _, layout := range queueLayouts {
		t.Run(layout.name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				posts := 0
				cloud := &fakeCloud{got: map[string]int{}, answer: func(string) (int, error) {
					if posts++; posts <= stuckAttempts {
						return http.StatusServiceUnavailable, nil
					}
					return http.StatusOK, nil
				}}
				for _, name := range records(0, 64) {
					if err := layout.put(outbox{dir: dir}, newEntry(time.Now().Add(90*time.Second-maxOutboxAge), Logs, 1), mustMarshal(t, oneSessionLog("s1", name))); err != nil {
						t.Fatal(err)
					}
				}
				opts := Options{Dir: dir, Token: token, HTTP: &http.Client{Transport: cloud}, Grace: time.Second}
				layout.opts(&opts)
				r := newRelay(opts)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() { r.Run(ctx); close(done) }()
				defer func() { cancel(); <-done }()
				time.Sleep(3 * time.Minute)
				if missing := cloud.missing(records(0, 64)); len(missing) != 0 || posts != stuckAttempts+1 {
					t.Errorf("%d of 64 records lost after %d requests, want none after %d", len(missing), posts, stuckAttempts+1)
				}
			})
		})
	}
}

func TestAnotherKindsLongWaitDoesNotOutlastAnOldRecord(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		queue(records(0, 1)...)
		time.Sleep(maxOutboxAge - 59*time.Minute)
		queue(records(1, 2)...)
		recovers := time.Now().Add(90 * time.Second)
		cloud.answer = func(body string) (int, error) {
			switch {
			case strings.Contains(body, "metric"):
				return http.StatusForbidden, nil
			case strings.Contains(body, "rec-000") && time.Now().Before(recovers):
				return http.StatusInternalServerError, nil
			}
			return http.StatusOK, nil
		}
		work, stop := start()
		defer stop()
		time.Sleep(4 * time.Minute)
		work("metric")
		time.Sleep(time.Hour)
		if missing := cloud.missing(records(0, 2)); len(missing) != 0 {
			t.Errorf("%v expired behind a refused metric", missing)
		}
	})
}

func TestAServersLongDelayIsNotStretched(t *testing.T) {
	wait := time.Duration(0)
	for range 4 {
		wait = nextBackoff(wait, 8*time.Minute)
	}
	if wait != 8*time.Minute {
		t.Errorf("a server that keeps asking for 8 minutes is tried after %s", wait)
	}
}

func TestAKindThatRecoversDoesNotQueueBehindOneThatFails(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		recovers := time.Now().Add(10 * time.Minute)
		cloud.answer = func(body string) (int, error) {
			if strings.Contains(body, "rec-") && time.Now().After(recovers) {
				return http.StatusOK, nil
			}
			return http.StatusServiceUnavailable, nil
		}
		queue(records(0, 1)...)
		work, stop := start()
		defer stop()
		for range 64 {
			work("metric")
		}
		time.Sleep(20 * time.Minute)
		if len(cloud.missing(records(0, 1))) != 0 {
			t.Error("the log still waits ten minutes after the server would take it, behind failing metrics")
		}
	})
}

func TestAKindSentOneByOneLeavesOthersInBatches(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		logs, metrics := 0, 0
		cloud.answer = func(body string) (int, error) {
			if !strings.Contains(body, "rec-") {
				if logs >= stuckAttempts {
					metrics++
				}
			} else if logs++; logs <= stuckAttempts {
				return http.StatusServiceUnavailable, nil
			}
			return http.StatusOK, nil
		}
		queue(records(0, 1)...)
		work, stop := start()
		defer stop()
		for range 64 {
			work("metric")
		}
		for _, name := range records(1, 64) {
			work(name)
		}
		time.Sleep(10 * time.Minute)
		if len(cloud.missing(records(0, 64))) != 0 || metrics > 2 {
			t.Errorf("%d logs missing, the waiting metrics took %d requests; want one or two", len(cloud.missing(records(0, 64))), metrics)
		}
	})
}

func TestFailuresOfOneKindDoNotSplitAnother(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), _ string) {
		logs, metrics := 0, 0
		cloud.answer = func(body string) (int, error) {
			if strings.Contains(body, "rec-") {
				if logs++; logs <= stuckAttempts {
					return http.StatusServiceUnavailable, nil
				}
			} else if logs >= stuckAttempts {
				if metrics++; metrics == 1 {
					return http.StatusServiceUnavailable, nil
				}
			}
			return http.StatusOK, nil
		}
		queue(records(0, 1)...)
		work, stop := start()
		defer stop()
		time.Sleep(time.Second)
		for range 64 {
			work("metric")
		}
		time.Sleep(10 * time.Minute)
		if len(cloud.missing(records(0, 1))) != 0 || metrics > 3 {
			t.Errorf("the metrics took %d requests after one failure of their own, want at most three", metrics)
		}
	})
}

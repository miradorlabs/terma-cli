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

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type fakeCloud struct {
	mu     sync.Mutex
	answer func(body string) (int, error)
	got    map[string]int
}

func (c *fakeCloud) RoundTrip(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	code, err := c.answer(string(body))
	if err != nil {
		return nil, err
	}
	if code == http.StatusOK {
		for _, word := range strings.FieldsFunc(string(body), func(r rune) bool { return r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9') }) {
			if strings.HasPrefix(word, "rec-") {
				c.got[word]++
			}
		}
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(nil)), Request: req}, nil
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
				if n := countFiles(t, filepath.Join(dir, deadDir)); n != 0 {
					t.Fatalf("%d records set aside after ten minutes", n)
				}
				workFor := func(hours int) {
					for range hours * 4 {
						work("live")
						time.Sleep(15 * time.Minute)
					}
				}
				workFor(12)
				if n := countFiles(t, dir); n != 2 {
					t.Fatalf("%d records kept after half a day of refusals, want both", n)
				}
				workFor(14)
				losses, err := ReadOutboxLosses(dir)
				if err != nil || losses.Counts[sendas.LostRefused] != 2 || countFiles(t, filepath.Join(dir, deadDir)) != 2 || countFiles(t, dir) != 2 {
					t.Fatalf("losses %+v (%v), %d files of which %d set aside; want both records set aside and counted", losses, err, countFiles(t, dir), countFiles(t, filepath.Join(dir, deadDir)))
				}
			})
		})
	}
}

func TestARecordAcceptedAfterRefusalsIsNotLost(t *testing.T) {
	inEveryQueue(t, func(t *testing.T, cloud *fakeCloud, queue func(...string), start func() (func(string), func()), dir string) {
		cloud.answer = func(body string) (int, error) {
			if strings.Contains(body, "rec-000") {
				return http.StatusInternalServerError, nil
			}
			return http.StatusOK, nil
		}
		queue(records(0, 10)...)
		work, stop := start()
		defer stop()
		for range 20 {
			work("live")
			time.Sleep(time.Hour)
		}
		cloud.set(always(http.StatusOK))
		time.Sleep(time.Hour + time.Minute)
		if missing := cloud.missing(records(0, 10)); len(missing) > 0 || countFiles(t, dir) != 0 {
			t.Fatalf("never delivered: %v; %d files left", missing, countFiles(t, dir))
		}
	})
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

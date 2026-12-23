package daemon

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestCoachSyncBackoffPerAPIHost(t *testing.T) {
	for _, tc := range []struct {
		name        string
		refusal     notifications.Refusal
		retry, wait time.Duration
	}{
		{"unsupported", notifications.Unsupported, 0, 6 * time.Hour},
		{"signed out", notifications.SignedOut, 0, 30 * time.Minute},
		{"retry after", notifications.Throttled, 73 * time.Second, 73 * time.Second},
		{"default throttle", notifications.Throttled, 0, 15 * time.Minute},
		{"transient", notifications.Transient, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1800000000, 0)
			cfg := &config.Config{APIURL: "https://one.example"}
			calls := 0
			worker := CoachSync{
				StateDir: t.TempDir(),
				Now:      func() time.Time { return now },
				Getenv:   func(string) string { return "" },
				Deps: Deps{
					LoadConfig: func() (*config.Config, error) { return cfg, nil },
					SyncCoachGuide: func(ctx context.Context, got *config.Config) error {
						calls++
						deadline, ok := ctx.Deadline()
						if got != cfg || !ok || time.Until(deadline) > 15*time.Second || ctx.Err() != nil {
							t.Error("missing config or timeout")
						}
						return &notifications.FetchError{Refusal: tc.refusal, RetryAfter: tc.retry, Err: errors.New("refused")}
					},
				},
			}
			if err := notifications.OptIn(worker.StateDir, now); err != nil {
				t.Fatal(err)
			}
			pass := func(want int) {
				t.Helper()
				worker.Pass(t.Context())
				if calls != want {
					t.Fatalf("at %v, calls = %d, want %d", now, calls, want)
				}
			}
			pass(1)
			if tc.wait == 0 {
				pass(2)
				return
			}
			now = now.Add(tc.wait - time.Nanosecond)
			pass(1)
			cfg.APIURL = "https://two.example"
			pass(2)
			cfg.APIURL = "https://one.example"
			now = now.Add(time.Nanosecond)
			pass(3)
		})
	}
}

func TestCoachSyncSkipsInactiveAndServerKeyProfiles(t *testing.T) {
	now := time.Unix(1800000000, 0)
	cfg := &config.Config{}
	var loadErr error
	off := ""
	worker := CoachSync{
		StateDir: t.TempDir(),
		Now:      func() time.Time { return now },
		Getenv: func(key string) string {
			if key == coach.OffEnv {
				return off
			}
			return ""
		},
		Deps: Deps{
			LoadConfig:     func() (*config.Config, error) { return cfg, loadErr },
			SyncCoachGuide: func(context.Context, *config.Config) error { t.Fatal("unexpected guide sync"); return nil },
		},
	}
	worker.Pass(t.Context())
	if err := notifications.OptIn(worker.StateDir, now); err != nil {
		t.Fatal(err)
	}
	off = "off"
	worker.Pass(t.Context())
	off = ""
	cfg.ServerKeySignIn = true
	worker.Pass(t.Context())
	cfg.ServerKeySignIn = false
	cfg.APIKey = "fixture"
	worker.Pass(t.Context())
	cfg.APIKey = ""
	loadErr = errors.New("unreadable config")
	worker.Pass(t.Context())
	loadErr = nil
	cfg = nil
	worker.Pass(t.Context())
	cfg = &config.Config{}
	if _, err := (notifications.Command{Verb: "snooze"}).Run(worker.StateDir, now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	worker.Pass(t.Context())
}

func TestCoachSyncFetchesAsSoonAsTheRelayStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		var fetched []time.Duration
		worker := CoachSync{StateDir: t.TempDir(), Getenv: func(string) string { return "" }, Deps: Deps{
			LoadConfig: func() (*config.Config, error) { return &config.Config{}, nil },
			SyncCoachGuide: func(context.Context, *config.Config) error {
				fetched = append(fetched, time.Since(began))
				return nil
			},
		}}
		ctx, cancel := context.WithCancel(t.Context())
		go worker.Run(ctx)
		synctest.Wait()
		cancel()
		if len(fetched) != 1 || fetched[0] != 0 {
			t.Fatalf("fetched at %v, want once at the start", fetched)
		}
	})
}

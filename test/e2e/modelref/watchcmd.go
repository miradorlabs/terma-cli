package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	envSlackWebhook = "SLACK_WEBHOOK_URL"
	slackPatience   = 15 * time.Second
)

func watch(c *client, statePath string, length, every time.Duration, dryRun bool) error {
	webhook := os.Getenv(envSlackWebhook)
	if webhook == "" && !dryRun {
		return fmt.Errorf("$%s is not set: nothing could be posted (-dry-run only logs)", envSlackWebhook)
	}
	state := &watchState{SchemaVersion: schemaVersion}
	if err := readOptional(statePath, state); err != nil {
		return err
	}
	if len(state.Sources) == 0 {
		fmt.Printf("::warning::%s: nothing remembered: what each source names first is taken as known, not posted\n", statePath)
	}
	if state.Sources == nil {
		state.Sources = map[string]string{}
	}
	if state.Models == nil {
		state.Models = map[string]KnownModel{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), length)
	defer cancel()
	w := &watcher{state: state, patience: readPatience, retry: retryAfter, now: func() time.Time { return time.Now().UTC() }, log: os.Stdout,
		save: func(s *watchState) error { return writeJSON(statePath, s) },
		post: slackPoster(c, webhook)}
	if dryRun {
		w.save = func(*watchState) error { return nil }
		w.post = func(*SlackMessage) error { return nil }
	}
	if failed := w.run(ctx, watchedSources(c, every)); len(failed) > 0 {
		return fmt.Errorf("not read or not posted by the end, see the warnings: %s", strings.Join(failed, ", "))
	}
	return nil
}

func slackPoster(c *client, webhook string) func(*SlackMessage) error {
	once := *c
	once.tries = 1
	return func(m *SlackMessage) error {
		ctx, cancel := context.WithTimeout(context.Background(), slackPatience)
		defer cancel()
		resp, err := once.post(ctx, webhook, nil, m)
		if err != nil {
			if secret := (*url.Error)(nil); errors.As(err, &secret) {
				err = secret.Err
			}
			return fmt.Errorf("slack: %w", err)
		}
		if resp.Status != http.StatusOK {
			return fmt.Errorf("slack: HTTP %d", resp.Status)
		}
		return nil
	}
}

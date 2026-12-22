package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"
)

const envSlackWebhook = "SLACK_WEBHOOK_URL"

func watch(c *client, statePath string, length, every time.Duration) error {
	state := &watchState{SchemaVersion: schemaVersion}
	if err := readOptional(statePath, state); err != nil {
		return err
	}
	if state.Sources == nil {
		state.Sources = map[string]string{}
	}
	if state.Models == nil {
		state.Models = map[string]KnownModel{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), length)
	defer cancel()
	w := &watcher{state: state, now: func() time.Time { return time.Now().UTC() }, log: os.Stdout,
		save: func(s *watchState) error { return writeJSON(statePath, s) },
		post: slackPoster(c, os.Getenv(envSlackWebhook))}
	w.run(ctx, watchedSources(c, every))
	return nil
}

func slackPoster(c *client, webhook string) func(*SlackMessage) error {
	return func(m *SlackMessage) error {
		if webhook == "" {
			fmt.Println("::notice::No Slack webhook: not posted.")
			return nil
		}
		resp, err := c.post(context.Background(), webhook, nil, m)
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

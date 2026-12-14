package api

import (
	"context"
	"errors"

	"github.com/miradorlabs/terma-cli/internal/notifications"
)

const pollNotificationsPath = "/v1/harness-notifications/poll"

func (c *Client) PendingHarnessNotifications(ctx context.Context, req notifications.Request) (notifications.Response, error) {
	if c.apiKey != "" {
		return notifications.Response{}, errors.New("harness notifications are read with a person's sign-in, not a server key")
	}
	if req.Harness == "" || req.SessionID == "" {
		return notifications.Response{}, errors.New("harness notifications are read for one harness session")
	}
	var resp notifications.Response
	if err := c.Post(ctx, pollNotificationsPath, req, &resp); err != nil {
		return notifications.Response{}, err
	}
	return resp, nil
}

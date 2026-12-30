package policy

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

var ErrServerKeyNotifications = errors.New("harness notifications are read with a person's sign-in; a server-key profile reads none")

func (s Source) PendingNotifications(ctx context.Context, cfg *config.Config, account string, t routing.Project, req notifications.Request) (notifications.Response, error) {
	resp, err := s.pendingNotifications(ctx, cfg, account, t, req)
	if err != nil {
		return notifications.Response{}, classifyNotifications(err)
	}
	return resp, nil
}

func (s Source) pendingNotifications(ctx context.Context, cfg *config.Config, account string, t routing.Project, req notifications.Request) (notifications.Response, error) {
	if t.ProjectID == "" || t.OrganizationID == "" || t.AuthURL == "" {
		return notifications.Response{}, errors.New("notifications are read only with a project, organization and environment")
	}
	if t.AuthURL != cfg.AuthURL {
		return notifications.Response{}, fmt.Errorf("project %s: %w (%s, not %s)", t.ProjectID, ErrOtherEnvironment, t.AuthURL, cfg.AuthURL)
	}
	if cfg.ServerKeySignIn || cfg.APIKey != "" {
		return notifications.Response{}, ErrServerKeyNotifications
	}
	scoped := *cfg
	scoped.ProjectID, scoped.OrganizationID, scoped.APIKey = t.ProjectID, t.OrganizationID, ""
	client, err := s.personClient(&scoped, account, t)
	if err != nil {
		return notifications.Response{}, err
	}
	return client.PendingHarnessNotifications(ctx, req)
}

func classifyNotifications(err error) error {
	fe := &notifications.FetchError{Refusal: notifications.Transient, Err: err}
	apiErr, isAPI := errors.AsType[*api.Error](err)
	switch {
	case isAPI && apiErr.StatusCode == http.StatusTooManyRequests:
		fe.Refusal, fe.RetryAfter = notifications.Throttled, apiErr.RetryAfter
	case isAPI && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusNotImplemented):
		fe.Refusal = notifications.Unsupported
	case isAPI && apiErr.WebPage:
	case isAPI && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden),
		errors.Is(err, ErrServerKeyNotifications),
		Classify(err) == routing.SignIn:
		fe.Refusal = notifications.SignedOut
	}
	return fe
}

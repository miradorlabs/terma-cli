package policy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

var ErrServerKeyCoachGuide = errors.New("a server-key profile cannot read a person's coach guide")

func (s Source) SyncCoachGuide(ctx context.Context, cfg *config.Config, stateDir string) error {
	if cfg.ServerKeySignIn || cfg.APIKey != "" {
		return &notifications.FetchError{Refusal: notifications.SignedOut, Err: ErrServerKeyCoachGuide}
	}
	if err := s.syncCoachGuide(ctx, cfg, stateDir); err != nil {
		return classifyNotifications(err)
	}
	return nil
}

func (s Source) syncCoachGuide(ctx context.Context, cfg *config.Config, stateDir string) error {
	account, gen, active := auth.AccountStatus(cfg.Dir, cfg.ProfileName)
	if !active || !auth.ValidAccountKey(account) || cfg.Account != account {
		return fmt.Errorf("sync coach guide: %w", auth.ErrNotLoggedIn)
	}
	cred, err := auth.LoadCredential(cfg.Dir, cfg.ProfileName)
	if err != nil {
		return err
	}
	if cred.Account() != account {
		return ErrCredentialAccount
	}
	scoped := *cfg
	scoped.ProjectID, scoped.OrganizationID, scoped.APIKey = "", "", ""
	client, err := api.New(&scoped, api.Options{Version: s.Version, Credential: cred})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	var etag string
	if have, _, ok := coach.ReadEnvelope(stateDir, account); ok && have.Env == cfg.APIURL {
		etag = have.ETag
	}
	g, notModified, err := client.GetCoachGuide(ctx, etag)
	if err != nil || notModified {
		return err
	}
	if g.FormatMajor != coach.FormatMajor {
		return fmt.Errorf("unsupported coach guide format %d", g.FormatMajor)
	}
	doc, err := coach.Parse([]byte(g.Body))
	if err != nil {
		return err
	}
	if doc.Version != g.Version || doc.ID != g.GuideID {
		return errors.New("coach guide ID or version does not match its body")
	}
	still := func() bool {
		a, g2, act := auth.AccountStatus(cfg.Dir, cfg.ProfileName)
		return act && a == account && g2 == gen
	}
	return coach.Publish(stateDir, coach.Envelope{
		Account: account, Env: cfg.APIURL, GuideID: g.GuideID, Version: g.Version,
		FormatMajor: g.FormatMajor, ETag: g.ETag, FetchedAt: time.Now().UTC(), Body: g.Body,
	}, still)
}

package api

import (
	"context"
	"net/http"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
)

type Enforcement string

const (
	Enforced Enforcement = "ENFORCED"
	Pending  Enforcement = "PENDING"
)

func RevokeRefreshToken(ctx context.Context, authURL, version, refreshToken string) (Enforcement, error) {
	c := NewAnonymous(authURL, version)
	var out struct {
		Enforcement Enforcement `json:"enforcement"`
	}
	resp, err := c.attemptAs(ctx, authHost, http.MethodPost, revokePath, struct {
		RefreshToken string `json:"refresh_token"`
	}{refreshToken}, false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := decode(resp, &out); err != nil {
		return "", err
	}
	return out.Enforcement, nil
}

func RevokeLegacySession(ctx context.Context, authURL, version, accessToken string) error {
	c := NewAnonymous(authURL, version)
	c.credential = &auth.Credential{AccessToken: accessToken}
	resp, err := c.attemptAs(ctx, authHost, http.MethodPost, legacyRevokePath, nil, true)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return decode(resp, nil)
}

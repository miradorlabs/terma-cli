package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
)

type Enforcement string

const (
	Enforced Enforcement = "ENFORCED"
	Pending  Enforcement = "PENDING"
)

func RevokeRefreshToken(ctx context.Context, authURL, version, refreshToken string) (Enforcement, error) {
	return revokeToken(ctx, authURL, version, refreshToken, revokePath)
}

func RevokeInterruptedToken(ctx context.Context, authURL, version, refreshToken string) (Enforcement, error) {
	return revokeToken(ctx, authURL, version, refreshToken, revokePath+"/interrupted")
}

func revokeToken(ctx context.Context, authURL, version, refreshToken, path string) (Enforcement, error) {
	c := NewAnonymous(authURL, version)
	var out struct {
		Enforcement Enforcement `json:"enforcement"`
	}
	resp, err := c.attemptAs(ctx, authHost, http.MethodPost, path, struct {
		RefreshToken string `json:"refresh_token"`
	}{refreshToken}, false)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := decode(resp, &out); err != nil {
		return "", err
	}
	if out.Enforcement != Enforced && out.Enforcement != Pending {
		return "", errors.New("the server did not confirm revocation")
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

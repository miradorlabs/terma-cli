package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

// Agents keep presenting the relay token they were launched with, and their settings hold it.
// So cleanup and teardown keep the token aside: a teardown recognises by it the settings that
// are this setup's, and so does the setup of a newer terma, which reads the same file.
// Removing the token still stops collection, since without it no relay runs.

// RetiredTokenFile is the token cleanup or teardown set aside and the sign-in it served, in the
// state directory.
const RetiredTokenFile = "retired-relay-token.json"

type retiredToken struct {
	Token          string    `json:"token"`
	OrganizationID string    `json:"organization_id"`
	AuthURL        string    `json:"auth_url"`
	RetiredAt      time.Time `json:"retired_at"`
}

// Identity is the sign-in a relay token serves: cfg's organization, as the relay resolves
// it (Prepare), and its auth service.
func Identity(cfg *config.Config) (org, authURL string) {
	org = cfg.OrganizationID
	if org == "" {
		if cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName); err == nil && cred.CheckEnvironment(cfg.AuthURL) == nil {
			org = cred.OrganizationID
		}
	}
	return org, cfg.AuthURL
}

// RetireToken stops the relay's token from being used, keeping it in RetiredTokenFile even
// when its sign-in is unknown: whoever undoes the agents' settings recognises them by it. One
// setup did not generate recognises nothing, and is only removed.
func RetireToken(stateDir, org, authURL string) error {
	path := claim.TokenPath(stateDir)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if token := strings.TrimSpace(string(data)); config.ValidRelayToken(token) {
		kept, err := json.Marshal(retiredToken{Token: token, OrganizationID: org, AuthURL: authURL, RetiredAt: time.Now().UTC()})
		if err != nil {
			return err
		}
		if err := config.WriteFileAtomic(filepath.Join(stateDir, RetiredTokenFile), append(kept, '\n'), 0o600); err != nil {
			return err
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// RetiredToken is the token kept in RetiredTokenFile, "" when there is none setup generated.
func RetiredToken(stateDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(stateDir, RetiredTokenFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var r retiredToken
	if json.Unmarshal(data, &r) != nil || !config.ValidRelayToken(r.Token) {
		return "", nil
	}
	return r.Token, nil
}

// DiscardRetiredToken forgets a retired token: signing out ends the sign-in it served.
func DiscardRetiredToken(stateDir string) error {
	if err := os.Remove(filepath.Join(stateDir, RetiredTokenFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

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

const RetiredTokenFile = "retired-relay-token.json"

type retiredToken struct {
	Token          string    `json:"token"`
	Account        string    `json:"account"`
	OrganizationID string    `json:"organization_id,omitempty"`
	AuthURL        string    `json:"auth_url"`
	RetiredAt      time.Time `json:"retired_at"`
}

func (r retiredToken) owner() string {
	if r.Account == "" && r.OrganizationID != "" {
		return "organization:" + r.OrganizationID
	}
	return r.Account
}

func Identity(cfg *config.Config) (account, authURL string) {
	switch {
	case cfg.ServerKeySignIn:
		if cfg.OrganizationID != "" {
			account = "organization:" + cfg.OrganizationID
		}
	default:
		if cred, err := auth.LoadIdentity(cfg.Dir, cfg.ProfileName); err == nil && cred.CheckEnvironment(cfg.AuthURL) == nil && cred.UserID != "" {
			account = "user:" + cred.UserID
		}
	}
	return account, cfg.AuthURL
}

func RetireToken(stateDir, account, authURL string) error {
	token, err := Token(stateDir)
	if err != nil {
		return nil
	}
	if account != "" && authURL != "" && token != "" {
		data, err := json.Marshal(retiredToken{Token: token, Account: account, AuthURL: authURL, RetiredAt: time.Now().UTC()})
		if err != nil {
			return err
		}
		if err := config.WriteFileAtomic(filepath.Join(stateDir, RetiredTokenFile), append(data, '\n'), 0o600); err != nil {
			return err
		}
	}
	if err := os.Remove(claim.TokenPath(stateDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func ReviveToken(stateDir, account, authURL string) (string, bool) {
	retired := filepath.Join(stateDir, RetiredTokenFile)
	data, err := os.ReadFile(retired)
	if err != nil {
		return "", false
	}
	var r retiredToken
	ok := json.Unmarshal(data, &r) == nil && account != "" && r.owner() == account && r.AuthURL == authURL &&
		r.Token != "" && !strings.ContainsAny(r.Token, " \t\r\n/")
	if !ok {
		_ = os.Remove(retired)
		return "", false
	}
	path := claim.TokenPath(stateDir)
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil ||
		config.WriteFileAtomic(path, []byte(r.Token+"\n"), 0o600) != nil {
		return "", false
	}
	_ = os.Remove(retired)
	return r.Token, true
}

func DiscardRetiredToken(stateDir string) error {
	if err := os.Remove(filepath.Join(stateDir, RetiredTokenFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func RetiredToken(stateDir string) string {
	data, err := os.ReadFile(filepath.Join(stateDir, RetiredTokenFile))
	if err != nil {
		return ""
	}
	var r retiredToken
	if json.Unmarshal(data, &r) != nil {
		return ""
	}
	return r.Token
}

package auth

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func itemName(profile string) string {
	return "user-credential/" + profile
}

var deleteItem = func(dir, profile string) error { return secret.Delete(dir, itemName(profile)) }

type tokenPair struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	SessionID    string `json:"session_id,omitempty"`
}

var errTokensGone = fmt.Errorf("%w: the system keychain has no tokens for this sign-in", ErrNotLoggedIn)

func hydrate(dir, profile string, c *Credential) error {
	if c.AccessToken != "" {
		c.dropForeignMark()
		return nil
	}
	v, err := secret.Get(dir, itemName(profile))
	if errors.Is(err, secret.ErrNotFound) {
		return errTokensGone
	}
	if err != nil {
		return err
	}
	var pair tokenPair
	if json.Unmarshal([]byte(v), &pair) != nil || pair.AccessToken == "" ||
		pair.SessionID != "" && pair.SessionID != c.SessionID {
		return errTokensGone
	}
	c.AccessToken, c.RefreshToken = pair.AccessToken, pair.RefreshToken
	c.dropForeignMark()
	return nil
}

func keep(dir, profile string, cred, old *Credential, inFile bool) *Credential {
	c := *cred
	c.StaleKeychainItem = old.present() && (old.AccessToken == "" || old.StaleKeychainItem)
	if !inFile {
		pair, _ := json.Marshal(tokenPair{AccessToken: cred.AccessToken, RefreshToken: cred.RefreshToken, SessionID: cred.SessionID})
		err := secret.Set(dir, itemName(profile), string(pair))
		if err == nil {
			c.AccessToken, c.RefreshToken, c.StaleKeychainItem = "", "", false
			return &c
		}
		c.StaleKeychainItem = c.StaleKeychainItem || secret.MayLand(err)
	}
	return &c
}

func sweepStale(dir string) {
	file, err := loadCredentialFile(dir)
	if err != nil || !file.anyStale() {
		return
	}
	_ = mutateCredentialFile(dir, func(file credentialFile) {
		for profile, c := range file {
			if c.present() && c.StaleKeychainItem && c.AccessToken != "" && deleteItem(dir, profile) == nil {
				c.StaleKeychainItem = false
			}
		}
	})
}

func (f credentialFile) anyStale() bool {
	for _, c := range f {
		if c.present() && c.StaleKeychainItem {
			return true
		}
	}
	return false
}

func forget(dir, profile string, c *Credential) error {
	if c == nil || c.AccessToken != "" && !c.StaleKeychainItem {
		return nil
	}
	if err := deleteItem(dir, profile); err != nil {
		return fmt.Errorf("could not remove the sign-in from the system keychain: %w", err)
	}
	return nil
}

func (tx *Tx) settle(profile string, unindexed bool, err error) {
	switch {
	case err == nil:
		tx.after = append(tx.after, func() { sweepStale(tx.dir) })
	case unindexed:
		_ = deleteItem(tx.dir, profile)
	}
}

func Relocate(dir string) error {
	file, err := loadCredentialFile(dir)
	if err != nil || len(file) == 0 {
		return err
	}
	inFile := config.InsecureStorage(dir)
	for profile := range file {
		if err := relocate(dir, profile, inFile); err != nil {
			return err
		}
	}
	sweepStale(dir)
	return nil
}

func relocate(dir, profile string, inFile bool) error {
	return lockedWrite(dir, func(tx *Tx) error { return tx.relocate(profile, inFile) })
}

func (tx *Tx) relocate(profile string, inFile bool) error {
	dir := tx.dir
	moved := false
	err := tx.mutate(func(file credentialFile) {
		c := file.get(profile)
		switch {
		case c == nil:
		case !inFile && c.AccessToken != "":
			kept := keep(dir, profile, c, c, false)
			file[profile] = kept
			moved = kept.AccessToken == ""
		case inFile && c.AccessToken == "":
			indexed := *c
			if hydrate(dir, profile, c) == nil {
				file[profile] = keep(dir, profile, c, &indexed, true)
			}
		}
	})
	if err != nil && moved {
		_ = deleteItem(dir, profile)
	}
	return err
}

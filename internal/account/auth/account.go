package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const AccountKeyLen = 16

func ValidAccountKey(a string) bool {
	return len(a) == AccountKeyLen && strings.Trim(a, "0123456789abcdef") == ""
}

func AccountKey(authURL, userID string) string {
	if authURL == "" || userID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(authURL + "\n" + userID))
	return hex.EncodeToString(sum[:])[:AccountKeyLen]
}

func (c *Credential) Account() string { return AccountKey(c.AuthURL, c.UserID) }

func Account(dir, profile, authURL string) string {
	account, _ := AccountAt(dir, profile)
	return account
}

var ErrSignInRetired = errors.New("this sign-in is retired: run `terma update`, then `terma setup`")

func MarkRetired(dir, profile, session string) error {
	return lockedWrite(dir, func(tx *Tx) error { return tx.MarkRetired(profile, session) })
}

func (tx *Tx) MarkRetired(profile, session string) error {
	return tx.mutate(func(file credentialFile) {
		if c := file.get(profile); c != nil && c.RetiredAt.IsZero() && (session == "" || c.SessionID == session) {
			c.RetiredAt = time.Now().UTC()
		}
	})
}

func Retired(dir, profile string) bool {
	cred, err := LoadIdentity(dir, profile)
	return err == nil && !cred.RetiredAt.IsZero()
}

package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
)

type Tx struct {
	dir   string
	after []func()
}

var lockWait = 3*secret.WriteTimeout + 2*time.Minute

func lockedWrite(dir string, fn func(tx *Tx) error) error {
	return Locked(context.Background(), dir, fn)
}

func Locked(ctx context.Context, dir string, fn func(tx *Tx) error) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, lockWait)
	unlock, err := lockCredentialFile(ctx, config.CredentialsPath(dir))
	cancel()
	if err != nil {
		return err
	}
	tx := &Tx{dir: dir}
	err = fn(tx)
	unlock()
	for _, f := range tx.after {
		f()
	}
	return err
}

func (tx *Tx) Load(profile string) (*Credential, error) {
	cred, err := LoadCredential(tx.dir, profile)
	if errors.Is(err, errTokensGone) {
		return nil, ErrTokensUnreadable
	}
	return cred, err
}

var ErrTokensUnreadable = errors.New("user-credentials.json lists this sign-in, but its tokens could not be read from the system keychain")

func (tx *Tx) Update(profile string, cred *Credential) error {
	inFile := config.InsecureStorage(tx.dir)
	var unindexed bool
	err := tx.mutate(func(file credentialFile) {
		old := file.get(profile)
		if old != nil && old.AccessToken != "" {
			inFile = true
		}
		kept := keep(tx.dir, profile, cred, old, inFile)
		unindexed = old == nil && kept.AccessToken == ""
		file[profile] = kept
	})
	tx.after = append(tx.after, func() { afterSave(tx.dir, profile, unindexed, err) })
	return err
}

func (tx *Tx) MarkRefreshInDoubt(profile, session, refreshToken string, since time.Time) error {
	found := false
	err := tx.mutate(func(file credentialFile) {
		if c := file.get(profile); c != nil && c.SessionID == session {
			c.RefreshInDoubtSince, c.RefreshInDoubtFor, found = since, "", true
			if !since.IsZero() {
				c.RefreshInDoubtFor = tokenHash(refreshToken)
			}
		}
	})
	if err == nil && !found {
		return errors.New("the stored sign-in is no longer this session")
	}
	return err
}

func (tx *Tx) mutate(mutate func(credentialFile)) error {
	return tx.mutateIf(func(file credentialFile) bool { mutate(file); return true })
}

func (tx *Tx) mutateIf(mutate func(credentialFile) bool) error {
	file, err := loadCredentialFile(tx.dir)
	if err != nil {
		return err
	}
	was := file.signedInAs()
	if !mutate(file) {
		return nil
	}
	file.stampGenerations(was)
	return saveCredentialFile(config.CredentialsPath(tx.dir), file)
}

package auth

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

var ErrNotLoggedIn = errors.New("not logged in")

type Credential struct {
	AccessToken         string    `json:"access_token,omitempty"`
	RefreshToken        string    `json:"refresh_token,omitempty"`
	ExpiresAt           time.Time `json:"expires_at"`
	SessionID           string    `json:"session_id"`
	FamilyID            string    `json:"family_id,omitempty"`
	AuthURL             string    `json:"auth_url"`
	UserEmail           string    `json:"user_email,omitempty"`
	UserID              string    `json:"user_id"`
	Label               string    `json:"label,omitempty"`
	RefreshInDoubtSince time.Time `json:"refresh_in_doubt_since,omitzero"`
	RetiredAt           time.Time `json:"retired_at,omitzero"`
	RefreshInDoubtFor   string    `json:"refresh_in_doubt_for,omitempty"`
	StaleKeychainItem   bool      `json:"stale_keychain_item,omitempty"`
	Generation          uint64    `json:"generation,omitempty"`
}

func (c *Credential) dropForeignMark() {
	if c.RefreshInDoubtFor != "" && c.RefreshInDoubtFor != tokenHash(c.RefreshToken) {
		c.RefreshInDoubtSince, c.RefreshInDoubtFor = time.Time{}, ""
	}
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

type ErrWrongEnvironment struct {
	IssuedBy     string
	ConfiguredAs string
}

func (e *ErrWrongEnvironment) Error() string {
	return fmt.Sprintf(
		"this profile is logged in against %s but is now pointed at %s — run `terma setup` to sign in for this environment",
		e.IssuedBy, e.ConfiguredAs)
}

func (c *Credential) CheckEnvironment(authURL string) error {
	if c.AuthURL == "" {
		return ErrNotLoggedIn
	}
	if c.AuthURL == authURL {
		return nil
	}
	return &ErrWrongEnvironment{IssuedBy: c.AuthURL, ConfiguredAs: authURL}
}

func (c *Credential) Expired() bool {
	const skew = 60 * time.Second
	return c.ExpiresAt.IsZero() || time.Now().Add(skew).After(c.ExpiresAt)
}

func (c *Credential) present() bool { return c != nil && c.SessionID != "" }

type credentialFile map[string]*Credential

type signedInAs map[string]struct {
	account    string
	generation uint64
}

func (f credentialFile) signedInAs() signedInAs {
	out := signedInAs{}
	for profile, c := range f {
		if c == nil {
			continue
		}
		e := out[profile]
		e.generation, e.account = c.Generation, c.lane()
		out[profile] = e
	}
	return out
}

func (f credentialFile) stampGenerations(was signedInAs) {
	for profile, c := range f {
		if c == nil {
			delete(f, profile)
		}
	}
	for profile := range was {
		if _, ok := f[profile]; !ok {
			f[profile] = &Credential{}
		}
	}
	for profile, c := range f {
		before := was[profile]
		c.Generation = before.generation
		if c.lane() != before.account {
			c.Generation++
		}
		if !c.present() && c.Generation == 0 {
			delete(f, profile)
		}
	}
}

func (f credentialFile) get(profile string) *Credential {
	c := f[profile]
	if !c.present() {
		return nil
	}
	return c
}

func LoadCredential(dir, profile string) (*Credential, error) {
	file, err := loadCredentialFile(dir)
	if err != nil {
		return nil, err
	}
	cred := file.get(profile)
	if cred == nil {
		return nil, ErrNotLoggedIn
	}
	if err := hydrate(dir, profile, cred); err != nil {
		return nil, err
	}
	return cred, nil
}

func Profiles(dir string) ([]string, error) {
	file, err := loadCredentialFile(dir)
	if err != nil {
		return nil, err
	}
	profiles := make([]string, 0, len(file))
	for profile, c := range file {
		if c.present() {
			profiles = append(profiles, profile)
		}
	}
	slices.Sort(profiles)
	return profiles, nil
}

func AccountAt(dir, profile string) (account string, generation uint64) {
	account, generation, _ = AccountStatus(dir, profile)
	return account, generation
}

func AccountStatus(dir, profile string) (account string, generation uint64, active bool) {
	file, err := loadCredentialFile(dir)
	if err != nil {
		return sendas.AccountUnreadable, 0, false
	}
	c := file[profile]
	if c == nil {
		return "", 0, false
	}
	return c.lane(), c.Generation, c.present() && c.RetiredAt.IsZero()
}

func (c *Credential) lane() string {
	if !c.present() {
		return ""
	}
	return cmp.Or(c.Account(), sendas.AccountUnreadable)
}

func LoadIdentity(dir, profile string) (*Credential, error) {
	file, err := loadCredentialFile(dir)
	if err != nil {
		return nil, err
	}
	cred := file.get(profile)
	if cred == nil {
		return nil, ErrNotLoggedIn
	}
	cred.AccessToken, cred.RefreshToken = "", ""
	return cred, nil
}

func StoredInFile(dir, profile string) bool {
	file, err := loadCredentialFile(dir)
	if err != nil {
		return false
	}
	cred := file.get(profile)
	return cred != nil && cred.AccessToken != ""
}

func SaveCredential(dir, profile string, cred *Credential) (replaced *Credential, err error) {
	err = lockedWrite(dir, func(tx *Tx) error {
		replaced, err = tx.saveReplacing(profile, cred, config.InsecureStorage(dir))
		return err
	})
	if replaced != nil && replaced.SessionID == cred.SessionID {
		replaced = nil
	}
	return replaced, err
}

func (tx *Tx) saveReplacing(profile string, cred *Credential, inFile bool) (replaced *Credential, err error) {
	dir := tx.dir
	var unindexed bool
	var overwritten *Credential
	var unread error
	err = tx.mutateIf(func(file credentialFile) bool {
		old := file.get(profile)
		var indexed *Credential
		if old != nil {
			copied := *old
			indexed = &copied
			switch err := hydrate(dir, profile, old); {
			case err == nil:
				replaced = old
			case !errors.Is(err, errTokensGone) && !inFile && old.SessionID != cred.SessionID:
				unread = err
				return false
			}
		}
		kept := keep(dir, profile, cred, indexed, inFile)
		unindexed = old == nil && kept.AccessToken == ""
		if replaced != nil && indexed.AccessToken == "" {
			overwritten = replaced
		}
		file[profile] = kept
		return true
	})
	if err == nil && unread != nil {
		err = fmt.Errorf("read the sign-in it replaces from the system keychain: %w", unread)
	}
	if err != nil && overwritten != nil {
		pair, _ := json.Marshal(tokenPair{AccessToken: overwritten.AccessToken, RefreshToken: overwritten.RefreshToken, SessionID: overwritten.SessionID})
		_ = secret.Set(dir, itemName(profile), string(pair))
	}
	tx.settle(profile, unindexed, err)
	return replaced, err
}

func UpdateCredential(dir, profile string, cred *Credential) error {
	return lockedWrite(dir, func(tx *Tx) error { return tx.Update(profile, cred) })
}

func DeleteCredential(dir, profile string) error {
	return DeleteCredentialContext(context.Background(), dir, profile)
}

func DeleteCredentialContext(ctx context.Context, dir, profile string) error {
	return Locked(ctx, dir, func(tx *Tx) error {
		var gone *Credential
		err := tx.mutate(func(file credentialFile) {
			gone = file.get(profile)
			delete(file, profile)
		})
		if err != nil {
			return err
		}
		return forget(dir, profile, gone)
	})
}

func DeleteCredentialIf(dir, profile, refreshToken string) error {
	return lockedWrite(dir, func(tx *Tx) error { return tx.DeleteIf(profile, refreshToken) })
}

func (tx *Tx) DeleteIf(profile, refreshToken string) error {
	_, err := tx.deleteIf(profile, refreshToken)
	return err
}

func (tx *Tx) SignOutIf(profile, refreshToken string) error {
	gone, err := tx.deleteIf(profile, refreshToken)
	if err != nil {
		return err
	}
	return forget(tx.dir, profile, gone)
}

func (tx *Tx) deleteIf(profile, refreshToken string) (*Credential, error) {
	stored, err := tx.Load(profile)
	switch {
	case errors.Is(err, ErrNotLoggedIn):
		return nil, nil
	case err != nil:
		return nil, err
	case stored.RefreshToken != refreshToken:
		return nil, nil
	}
	var gone *Credential
	err = tx.mutate(func(file credentialFile) {
		gone = file.get(profile)
		delete(file, profile)
	})
	return gone, err
}

func mutateCredentialFile(dir string, mutate func(credentialFile)) error {
	return lockedWrite(dir, func(tx *Tx) error { return tx.mutate(mutate) })
}

func loadCredentialFile(dir string) (credentialFile, error) {
	path := config.CredentialsPath(dir)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return credentialFile{}, nil
	}
	if err != nil {
		return nil, &config.DamagedFileError{Path: path, Err: err}
	}
	var file credentialFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, &config.DamagedFileError{Path: path, Err: err}
	}
	if file == nil {
		file = credentialFile{}
	}
	return file, nil
}

func saveCredentialFile(path string, file credentialFile) error {
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	return writeCredentialFile(path, append(data, '\n'), 0o600)
}

var writeCredentialFile = config.WriteFileAtomic

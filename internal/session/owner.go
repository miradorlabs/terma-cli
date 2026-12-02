package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const ownerExt = ".owner"

type owner struct {
	account string
	claimed bool
}

func (o owner) effective(fallback string) string {
	if o.claimed {
		return o.account
	}
	return fallback
}

func (o owner) conflicts(account string) bool {
	return o.claimed && conflicts(o.account, account)
}

func (o owner) admits(stored bool, storedAccount, account string) bool {
	if o.conflicts(account) {
		return false
	}
	return !stored || !conflicts(storedAccount, account)
}

func (o owner) resolveAccount(stored bool, storedAccount string, claims []string) string {
	if stored {
		return o.effective(storedAccount)
	}
	return o.effective(claimed(claims))
}

func (s *Store) ownerPath(k Key) string {
	return filepath.Join(s.dir, manifestsDir, k.Tool, k.ID+ownerExt)
}

var errEmptyOwner = errors.New("empty owner file")

func (s *Store) owner(k Key) (owner, error) {
	if !k.valid() {
		return owner{}, fmt.Errorf("invalid session %q of tool %q", k.ID, k.Tool)
	}
	data, err := os.ReadFile(s.ownerPath(k))
	if errors.Is(err, fs.ErrNotExist) {
		return owner{}, nil
	}
	if err != nil {
		return owner{}, err
	}
	if len(data) == 0 {
		return owner{}, fmt.Errorf("owner of %s: %w", k.ID, errEmptyOwner)
	}
	if data[0] != '"' {
		return owner{}, fmt.Errorf("owner of %s: not a JSON string", k.ID)
	}
	var account string
	if err := json.Unmarshal(data, &account); err != nil {
		return owner{}, fmt.Errorf("owner of %s: %w", k.ID, err)
	}
	return owner{account: account, claimed: true}, nil
}

func (s *Store) claim(k Key) (string, error) {
	for range 8 {
		o, err := s.owner(k)
		if errors.Is(err, errEmptyOwner) {
			if s.emptyOwnerWait != nil {
				s.emptyOwnerWait()
			} else {
				time.Sleep(time.Millisecond)
			}
			continue
		}
		if err != nil {
			return "", unreadableOwner(err)
		}
		if o.claimed {
			return o.account, nil
		}
		m, _, err := s.load(k)
		if err != nil {
			return "", unreadableOwner(err)
		}
		account := s.account
		if m != nil {
			account = m.Account
		}
		switch err := s.link(k, account); {
		case err == nil:
			return account, nil
		case !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrNotExist):
			if m != nil && conflicts(m.Account, s.account) {
				return "", ErrAccountConflict
			}
			return "", err
		}
	}
	return "", unreadableOwner(fmt.Errorf("the owner of %s could not be claimed", k.ID))
}

func (s *Store) link(k Key, account string) error {
	path := s.ownerPath(k)
	data, err := json.Marshal(account)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), config.TempPrefix+"*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	err = os.Link(f.Name(), path)
	if err == nil || errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return writeExclusive(path, data)
}

func writeExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func (s *Store) hasDeltas(k Key) bool {
	deltas, _ := filepath.Glob(filepath.Join(s.dir, manifestsDir, k.Tool, k.ID+deltaSep+"*"+deltaExt))
	return len(deltas) > 0
}

func (s *Store) pruneOwners(before time.Time) {
	tools, _ := os.ReadDir(filepath.Join(s.dir, manifestsDir))
	for _, t := range tools {
		if !t.IsDir() || !ValidID(t.Name()) {
			continue
		}
		dir := filepath.Join(s.dir, manifestsDir, t.Name())
		entries, _ := os.ReadDir(dir)
		hasFiles := make(map[string]bool)
		var owners []os.DirEntry
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			switch {
			case strings.HasSuffix(name, ownerExt):
				owners = append(owners, e)
			case strings.HasSuffix(name, manifestExt):
				hasFiles[strings.TrimSuffix(name, manifestExt)] = true
			case strings.HasSuffix(name, deltaExt):
				if id, _, ok := strings.Cut(strings.TrimSuffix(name, deltaExt), deltaSep); ok {
					hasFiles[id] = true
				}
			}
		}
		for _, e := range owners {
			id := strings.TrimSuffix(e.Name(), ownerExt)
			if !ValidID(id) || hasFiles[id] {
				continue
			}
			if info, err := e.Info(); err == nil && info.ModTime().Before(before) {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
}

package routing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
)

const StatesDir = "routing"

const lockWait = 5 * time.Second

var ErrNoState = errors.New("no routing state for this profile")

var ErrStateExists = errors.New("profile already has a routing state")

var ErrAccountMismatch = errors.New("routing state belongs to another account")

var ErrStaleGeneration = errors.New("routing state changed since it was read")

type Expect struct {
	Account           string
	StateID           string
	Generation        *int64
	ConsentGeneration *int64
}

func (e Expect) valid() error {
	if !ValidAccount(e.Account) {
		return fmt.Errorf("invalid expected account %q", e.Account)
	}
	if (e.Generation != nil || e.ConsentGeneration != nil) && e.StateID == "" {
		return errors.New("expected generation requires StateID (use State.Expect or State.ExpectConsent)")
	}
	return nil
}

func (e Expect) check(s State) error {
	if s.Account != e.Account {
		return fmt.Errorf("%w: on disk %s, expected %s", ErrAccountMismatch, s.Account, e.Account)
	}
	if e.StateID != "" && s.StateID != e.StateID {
		return fmt.Errorf("%w: state instance changed", ErrStaleGeneration)
	}
	if e.Generation != nil && s.Generation != *e.Generation {
		return fmt.Errorf("%w: on disk %d, expected %d", ErrStaleGeneration, s.Generation, *e.Generation)
	}
	if e.ConsentGeneration != nil && s.ConsentGeneration != *e.ConsentGeneration {
		return fmt.Errorf("%w: consent on disk %d, expected %d", ErrStaleGeneration, s.ConsentGeneration, *e.ConsentGeneration)
	}
	return nil
}

func StatePath(stateDir, profile string) (string, error) {
	if profile == "" || profile != filepath.Base(profile) || strings.HasPrefix(profile, ".") {
		return "", errors.New("invalid profile name for a routing state")
	}
	return filepath.Join(stateDir, StatesDir, profile+".json"), nil
}

func Load(stateDir, profile string) (State, bool, error) {
	path, err := StatePath(stateDir, profile)
	if err != nil {
		return State{}, false, err
	}
	return load(path, profile)
}

func load(path, profile string) (State, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return State{}, false, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.Profile != profile {
		return State{}, false, fmt.Errorf("%s belongs to profile %q", path, s.Profile)
	}
	if err := s.check(); err != nil {
		return State{}, false, fmt.Errorf("invalid routing state in %s: %w", path, err)
	}
	return s, true, nil
}

func Update(stateDir, profile string, expect Expect, change func(*State) error) (State, error) {
	return update(stateDir, profile, expect, false, change)
}

func UpdateSelection(stateDir, profile string, expect Expect, change func(*State) error) (State, error) {
	return update(stateDir, profile, expect, true, change)
}

func update(stateDir, profile string, expect Expect, selection bool, change func(*State) error) (State, error) {
	if err := expect.valid(); err != nil {
		return State{}, err
	}
	path, err := StatePath(stateDir, profile)
	if err != nil {
		return State{}, err
	}
	var out State
	err = flock.Locked(path, lockWait, func() error {
		s, ok, err := load(path, profile)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNoState
		}
		if err := expect.check(s); err != nil {
			return err
		}
		origGen, origConsent, origID := s.Generation, s.ConsentGeneration, s.StateID
		before, err := json.Marshal(s)
		if err != nil {
			return err
		}
		beforeConsent := consentFingerprint(s)
		if err := change(&s); err != nil {
			return err
		}
		if s.Profile != profile || s.Account != expect.Account || s.StateID != origID || s.Generation != origGen || s.ConsentGeneration != origConsent {
			return errors.New("routing update may not change profile, account, state_id, generation, or consent_generation")
		}
		if err := s.check(); err != nil {
			return err
		}
		if selection {
			if err := s.CheckSelection(); err != nil {
				return err
			}
		}
		after, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if bytes.Equal(before, after) {
			out = s
			return nil
		}
		s.Generation = origGen + 1
		if !beforeConsent.equal(consentFingerprint(s)) {
			s.ConsentGeneration = origConsent + 1
		}
		return writeAtomic(path, s, &out)
	})
	return out, err
}

func Create(stateDir, profile, account string, change func(*State) error) (State, error) {
	return create(stateDir, profile, account, false, change)
}

func CreateSelection(stateDir, profile, account string, change func(*State) error) (State, error) {
	return create(stateDir, profile, account, true, change)
}

func create(stateDir, profile, account string, selection bool, change func(*State) error) (State, error) {
	if !ValidAccount(account) {
		return State{}, fmt.Errorf("invalid account %q", account)
	}
	path, err := StatePath(stateDir, profile)
	if err != nil {
		return State{}, err
	}
	var out State
	err = flock.Locked(path, lockWait, func() error {
		_, ok, err := load(path, profile)
		if err != nil {
			return err
		}
		if ok {
			return fmt.Errorf("%w: %s", ErrStateExists, profile)
		}
		return writeFresh(path, profile, account, 1, 1, selection, change, &out)
	})
	return out, err
}

func Replace(stateDir, profile string, expectPrev *Expect, newAccount string, change func(*State) error) (State, error) {
	return replace(stateDir, profile, expectPrev, newAccount, false, change)
}

func ReplaceSelection(stateDir, profile string, expectPrev *Expect, newAccount string, change func(*State) error) (State, error) {
	return replace(stateDir, profile, expectPrev, newAccount, true, change)
}

func replace(stateDir, profile string, expectPrev *Expect, newAccount string, selection bool, change func(*State) error) (State, error) {
	if !ValidAccount(newAccount) {
		return State{}, fmt.Errorf("invalid new account %q", newAccount)
	}
	if expectPrev != nil {
		if err := expectPrev.valid(); err != nil {
			return State{}, fmt.Errorf("invalid expected previous state: %w", err)
		}
	}
	path, err := StatePath(stateDir, profile)
	if err != nil {
		return State{}, err
	}
	var out State
	err = flock.Locked(path, lockWait, func() error {
		prev, ok, err := load(path, profile)
		var nextGen, nextConsent int64 = 1, 1
		if expectPrev != nil {
			if err != nil {
				return err
			}
			if !ok {
				return ErrNoState
			}
			if err := expectPrev.check(prev); err != nil {
				return err
			}
			nextGen, nextConsent = prev.Generation+1, prev.ConsentGeneration+1
		} else if err == nil && ok {
			nextGen, nextConsent = prev.Generation+1, prev.ConsentGeneration+1
		}
		return writeFresh(path, profile, newAccount, nextGen, nextConsent, selection, change, &out)
	})
	return out, err
}

func ReplaceCorrupt(stateDir, profile, newAccount string, change func(*State) error) (State, error) {
	return replaceCorrupt(stateDir, profile, newAccount, false, change)
}

func ReplaceCorruptSelection(stateDir, profile, newAccount string, change func(*State) error) (State, error) {
	return replaceCorrupt(stateDir, profile, newAccount, true, change)
}

func replaceCorrupt(stateDir, profile, newAccount string, selection bool, change func(*State) error) (State, error) {
	if !ValidAccount(newAccount) {
		return State{}, fmt.Errorf("invalid new account %q", newAccount)
	}
	path, err := StatePath(stateDir, profile)
	if err != nil {
		return State{}, err
	}
	var out State
	err = flock.Locked(path, lockWait, func() error {
		_, ok, err := load(path, profile)
		if err == nil {
			if ok {
				return fmt.Errorf("%w: %s", ErrStateExists, profile)
			}
			return ErrNoState
		}
		return writeFresh(path, profile, newAccount, 1, 1, selection, change, &out)
	})
	return out, err
}

func writeFresh(path, profile, account string, nextGen, nextConsent int64, selection bool, change func(*State) error, out *State) error {
	stateID, err := NewEnrollmentID()
	if err != nil {
		return err
	}
	s := State{StateID: stateID, Profile: profile, Account: account}
	if err := change(&s); err != nil {
		return err
	}
	if s.Profile != profile || s.Account != account || s.StateID != stateID || s.Generation != 0 || s.ConsentGeneration != 0 {
		return errors.New("routing write may not change profile, account, state_id, generation, or consent_generation")
	}
	if err := s.check(); err != nil {
		return err
	}
	if selection {
		if err := s.CheckSelection(); err != nil {
			return err
		}
	}
	s.Generation = nextGen
	s.ConsentGeneration = nextConsent
	return writeAtomic(path, s, out)
}

type teamConsent struct {
	EnrollmentID   string
	OrganizationID string
	AuthURL        string
	TeamID         string
	Personal       bool
}

type consentState []teamConsent

func consentFingerprint(s State) consentState {
	cs := make(consentState, len(s.Teams))
	for i, t := range s.Teams {
		cs[i] = teamConsent{
			EnrollmentID:   t.EnrollmentID,
			OrganizationID: t.OrganizationID,
			AuthURL:        t.AuthURL,
			TeamID:         t.TeamID,
			Personal:       t.Personal,
		}
	}
	return cs
}

func (a consentState) equal(b consentState) bool { return slices.Equal(a, b) }

func Delete(stateDir, profile string, expect Expect) error {
	if err := expect.valid(); err != nil {
		return err
	}
	path, err := StatePath(stateDir, profile)
	if err != nil {
		return err
	}
	return flock.Locked(path, lockWait, func() error {
		s, ok, err := load(path, profile)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNoState
		}
		if err := expect.check(s); err != nil {
			return err
		}
		return os.Remove(path)
	})
}

func DeleteCorrupt(stateDir, profile string) error {
	path, err := StatePath(stateDir, profile)
	if err != nil {
		return err
	}
	return flock.Locked(path, lockWait, func() error {
		_, ok, err := load(path, profile)
		if err == nil {
			if !ok {
				return ErrNoState
			}
			return ErrStaleGeneration
		}
		return os.Remove(path)
	})
}

func writeAtomic(path string, s State, out *State) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := config.WriteFileAtomic(path, b, 0o600); err != nil {
		return err
	}
	*out = s
	return nil
}

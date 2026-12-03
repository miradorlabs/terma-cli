package secret

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

var ErrNotFound = errors.New("secret not found")

type UnavailableError struct {
	Err      error
	TimedOut bool
}

func (e *UnavailableError) Error() string { return "system keychain unavailable: " + e.Err.Error() }

func (e *UnavailableError) Unwrap() error { return e.Err }

func IsUnavailable(err error) bool {
	var u *UnavailableError
	return errors.As(err, &u)
}

func MayLand(err error) bool {
	var u *UnavailableError
	return errors.As(err, &u) && u.TimedOut
}

const (
	readTimeout  = 5 * time.Second
	WriteTimeout = time.Minute
)

type store interface {
	Set(service, user, password string) error
	Get(service, user string) (string, error)
	Delete(service, user string) error
}

type systemStore struct{}

func (systemStore) Set(service, user, password string) error {
	return keyring.Set(service, user, password)
}
func (systemStore) Get(service, user string) (string, error) { return keyring.Get(service, user) }
func (systemStore) Delete(service, user string) error        { return keyring.Delete(service, user) }

func Service(dir string) string { return "terma:" + encode(dir) }

func encode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~/:@", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func Get(dir, name string) (string, error) {
	return bounded(readTimeout, dir, name, func(s store, service, user string) (string, error) {
		return s.Get(service, user)
	})
}

func Set(dir, name, value string) error {
	_, err := bounded(WriteTimeout, dir, name, func(s store, service, user string) (string, error) {
		return "", s.Set(service, user, value)
	})
	return err
}

func Delete(dir, name string) error {
	_, err := bounded(readTimeout, dir, name, func(s store, service, user string) (string, error) {
		return "", s.Delete(service, user)
	})
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

var inFlight = make(chan struct{}, 4)

var busy = struct {
	sync.Mutex
	items map[string]chan struct{}
}{items: map[string]chan struct{}{}}

func bounded(timeout time.Duration, dir, name string, op func(s store, service, user string) (string, error)) (string, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	gaveUp := &UnavailableError{Err: fmt.Errorf("no answer in %s", timeout)}
	service, user := Service(dir), encode(name)
	key := service + "\x00" + user
	mine := make(chan struct{})
	for {
		busy.Lock()
		running, taken := busy.items[key]
		if !taken {
			busy.items[key] = mine
		}
		busy.Unlock()
		if !taken {
			break
		}
		select {
		case <-running:
		case <-deadline.C:
			return "", gaveUp
		}
	}
	free := func() {
		busy.Lock()
		delete(busy.items, key)
		busy.Unlock()
		close(mine)
	}
	select {
	case inFlight <- struct{}{}:
	case <-deadline.C:
		free()
		return "", gaveUp
	}
	type result struct {
		v   string
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			free()
			<-inFlight
		}()
		v, err := op(backend(dir), service, user)
		done <- result{v, err}
	}()
	select {
	case r := <-done:
		switch {
		case r.err == nil:
			return r.v, nil
		case errors.Is(r.err, keyring.ErrNotFound):
			return "", ErrNotFound
		case IsUnavailable(r.err):
			return "", r.err
		default:
			return "", &UnavailableError{Err: r.err}
		}
	case <-deadline.C:
		return "", &UnavailableError{Err: fmt.Errorf("no answer in %s", timeout), TimedOut: true}
	}
}

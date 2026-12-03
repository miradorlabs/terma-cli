package secret

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalando/go-keyring"
)

func backend(dir string) store {
	if !testing.Testing() || useSystemInTests {
		return systemStore{}
	}
	memory.mu.Lock()
	defer memory.mu.Unlock()
	switch memory.failing[dir] {
	case locked:
		return failingStore{err: errLocked}
	case slow:
		return failingStore{err: &UnavailableError{Err: errors.New("no answer"), TimedOut: true}}
	}
	if d := memory.delays[dir]; d > 0 {
		return delayedStore{store: &memory, delay: d}
	}
	return &memory
}

var useSystemInTests bool

var memory = memoryStore{items: map[string]string{}, failing: map[string]failure{}, delays: map[string]time.Duration{}}

var errRefused = errors.New("the keychain refused the item")

type failure int

const (
	locked failure = iota + 1
	slow
)

type memoryStore struct {
	mu       sync.Mutex
	items    map[string]string
	failing  map[string]failure
	delays   map[string]time.Duration
	refusing []string
	reads    map[string]int
}

func (m *memoryStore) Set(service, user, password string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.ContainsFunc(m.refusing, func(prefix string) bool { return strings.HasPrefix(service+"\x00"+user, prefix) }) {
		return errRefused
	}
	m.items[service+"\x00"+user] = password
	return nil
}

func (m *memoryStore) Get(service, user string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, watched := m.reads[service]; watched {
		m.reads[service]++
	}
	v, ok := m.items[service+"\x00"+user]
	if !ok {
		return "", keyring.ErrNotFound
	}
	return v, nil
}

func (m *memoryStore) Delete(service, user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[service+"\x00"+user]; !ok {
		return keyring.ErrNotFound
	}
	delete(m.items, service+"\x00"+user)
	return nil
}

type delayedStore struct {
	store
	delay time.Duration
}

func (d delayedStore) Set(service, user, password string) error {
	time.Sleep(d.delay)
	return d.store.Set(service, user, password)
}

type failingStore struct{ err error }

var errLocked = errors.New("the keychain is locked")

func (f failingStore) Set(string, string, string) error   { return f.err }
func (f failingStore) Get(string, string) (string, error) { return "", f.err }
func (f failingStore) Delete(string, string) error        { return f.err }

func FailForTest(t testing.TB, dir string) (unlock func()) { return failFor(t, dir, locked) }

func TimeOutForTest(t testing.TB, dir string) (unlock func()) { return failFor(t, dir, slow) }

func failFor(t testing.TB, dir string, f failure) (unlock func()) {
	memory.mu.Lock()
	memory.failing[dir] = f
	memory.mu.Unlock()
	unlock = func() {
		memory.mu.Lock()
		delete(memory.failing, dir)
		memory.mu.Unlock()
	}
	t.Cleanup(unlock)
	return unlock
}

func DelayForTest(t testing.TB, dir string, d time.Duration) {
	memory.mu.Lock()
	memory.delays[dir] = d
	memory.mu.Unlock()
	t.Cleanup(func() {
		memory.mu.Lock()
		delete(memory.delays, dir)
		memory.mu.Unlock()
	})
}

func RefuseForTest(t testing.TB, dir, prefix string) {
	refused := Service(dir) + "\x00" + prefix
	memory.mu.Lock()
	memory.refusing = append(memory.refusing, refused)
	memory.mu.Unlock()
	t.Cleanup(func() {
		memory.mu.Lock()
		memory.refusing = slices.DeleteFunc(memory.refusing, func(p string) bool { return p == refused })
		memory.mu.Unlock()
	})
}

func ReadsForTest(t testing.TB, dir string) func() int {
	service := Service(dir)
	memory.mu.Lock()
	if memory.reads == nil {
		memory.reads = map[string]int{}
	}
	memory.reads[service] = 0
	memory.mu.Unlock()
	t.Cleanup(func() {
		memory.mu.Lock()
		delete(memory.reads, service)
		if len(memory.reads) == 0 {
			memory.reads = nil
		}
		memory.mu.Unlock()
	})
	return func() int {
		memory.mu.Lock()
		defer memory.mu.Unlock()
		return memory.reads[service]
	}
}

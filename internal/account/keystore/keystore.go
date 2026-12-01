package keystore

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/secret"
	"github.com/miradorlabs/terma-cli/internal/account/serverkey"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
)

const fileName = "keys.json"

type file struct {
	Keys        map[string]string            `json:"keys"`
	HarnessKeys map[string]map[string]string `json:"harness_keys,omitempty"`
	Hosts       map[string]Hosts             `json:"hosts,omitempty"`
	Stale       []string                     `json:"stale_keychain_items,omitempty"`
	added       []string
}

func (f *file) mark(item string) {
	if !slices.Contains(f.Stale, item) {
		f.Stale = append(f.Stale, item)
	}
}

func (f *file) unmark(item string) {
	f.Stale = slices.DeleteFunc(f.Stale, func(s string) bool { return s == item })
}

func (f *file) live(item string) bool {
	for id, v := range f.Keys {
		if v == "" && projectItem(id) == item {
			return true
		}
	}
	for harness, keys := range f.HarnessKeys {
		for id, v := range keys {
			if v == "" && harnessItem(harness, id) == item {
				return true
			}
		}
	}
	return false
}

type Hosts struct {
	Env  string `json:"env,omitempty"`
	OTLP string `json:"otlp,omitempty"`
	API  string `json:"api,omitempty"`
}

func HostsOf(cfg *config.Config) Hosts {
	h := Hosts{OTLP: cfg.OTLPURL, API: cfg.APIURL}.normalized()
	if e, err := config.EndpointsFor(cfg.Environment); err == nil && e.OTLPURL == h.OTLP && e.APIURL == h.API {
		h.Env = cfg.Environment
	}
	return h
}

func (h Hosts) normalized() Hosts {
	return Hosts{Env: h.Env, OTLP: strings.TrimRight(h.OTLP, "/"), API: strings.TrimRight(h.API, "/")}
}

func (h Hosts) resolved() Hosts {
	if h.Env == "" {
		return h
	}
	e, err := config.EndpointsFor(h.Env)
	if err != nil {
		return h
	}
	return Hosts{Env: h.Env, OTLP: e.OTLPURL, API: e.APIURL}
}

func (f *file) recordHosts(dir, projectID, key string, hosts Hosts) {
	hosts = hosts.normalized()
	if hosts == (Hosts{}) {
		return
	}
	if _, known := f.Hosts[projectID]; known {
		if old, err := f.read(dir, f.Keys, projectID, projectItem(projectID)); old == key || secret.IsUnavailable(err) {
			return
		}
	}
	f.Hosts[projectID] = hosts
}

func projectItem(projectID string) string { return "key/" + projectID }

func harnessItem(harness, projectID string) string { return "key/" + harness + "/" + projectID }

func (f *file) read(dir string, entries map[string]string, id, item string) (string, error) {
	v, ok := entries[id]
	if !ok {
		return "", nil
	}
	if v == "" {
		var err error
		if v, err = secret.Get(dir, item); errors.Is(err, secret.ErrNotFound) {
			return "", nil
		} else if err != nil {
			return "", err
		}
	}
	if !serverkey.Is(v) {
		return "", nil
	}
	return v, nil
}

func (f *file) write(dir string, entries map[string]string, id, item, key string, inFile bool) {
	old, ok := entries[id]
	if ok && old != "" {
		inFile = true
	}
	if !inFile {
		err := secret.Set(dir, item, key)
		if err == nil {
			entries[id] = ""
			f.unmark(item)
			if !ok {
				f.added = append(f.added, item)
			}
			return
		}
		if secret.MayLand(err) {
			f.mark(item)
		}
	}
	if ok && old == "" {
		f.mark(item)
	}
	entries[id] = key
}

func path(dir string) string { return filepath.Join(dir, fileName) }

func load(dir string) (*file, error) {
	data, err := os.ReadFile(path(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return &file{Keys: map[string]string{}, HarnessKeys: map[string]map[string]string{}, Hosts: map[string]Hosts{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	if f.Keys == nil {
		f.Keys = map[string]string{}
	}
	if f.HarnessKeys == nil {
		f.HarnessKeys = map[string]map[string]string{}
	}
	if f.Hosts == nil {
		f.Hosts = map[string]Hosts{}
	}
	return &f, nil
}

const lockWait = 5 * time.Second

func update(dir string, edit func(f *file, inFile bool)) error {
	inFile := config.InsecureStorage(dir)
	var added []string
	err := flock.Locked(path(dir), lockWait, func() error {
		f, err := load(dir)
		if err != nil {
			return err
		}
		edit(f, inFile)
		added = f.added
		return save(dir, f)
	})
	if err != nil {
		for _, item := range added {
			_ = secret.Delete(dir, item)
		}
		return err
	}
	sweepStale(dir)
	return nil
}

func sweepStale(dir string) {
	if f, err := load(dir); err != nil || len(f.Stale) == 0 {
		return
	}
	_ = flock.Locked(path(dir), lockWait, func() error {
		f, err := load(dir)
		if err != nil {
			return err
		}
		var kept []string
		for _, item := range f.Stale {
			if !f.live(item) && secret.Delete(dir, item) != nil {
				kept = append(kept, item)
			}
		}
		if len(kept) == len(f.Stale) {
			return nil
		}
		f.Stale = kept
		return save(dir, f)
	})
}

func save(dir string, f *file) error {
	return config.WriteJSON(path(dir), f, 0o600)
}

func Get(dir, projectID string) (string, error) {
	f, err := load(dir)
	if err != nil {
		return "", nil
	}
	return f.read(dir, f.Keys, projectID, projectItem(projectID))
}

func Set(dir, projectID, key string, hosts Hosts) error {
	if projectID == "" || !serverkey.Is(key) {
		return errors.New("keystore: a project id and a server key are required")
	}
	return update(dir, func(f *file, inFile bool) {
		f.recordHosts(dir, projectID, key, hosts)
		f.write(dir, f.Keys, projectID, projectItem(projectID), key, inFile)
	})
}

func StoredInFile(dir, projectID string) bool {
	f, err := load(dir)
	return err == nil && f.Keys[projectID] != ""
}

func FilePath(dir string) string { return path(dir) }

func HostsFor(dir, projectID string) (Hosts, bool) {
	f, err := load(dir)
	if err != nil {
		return Hosts{}, false
	}
	h, ok := f.Hosts[projectID]
	return h.resolved(), ok
}

func CollectionProjects(dir string) []string {
	f, err := load(dir)
	if err != nil {
		return nil
	}
	ids := map[string]bool{}
	for id := range f.Keys {
		ids[id] = true
	}
	for _, keys := range f.HarnessKeys {
		for id := range keys {
			ids[id] = true
		}
	}
	var out []string
	for id := range ids {
		out = append(out, id)
	}
	return out
}

func Mask(key string) string { return serverkey.Mask(key) }

func GetFor(dir, harness, projectID string) (string, error) {
	f, err := load(dir)
	if err != nil {
		return "", nil
	}
	return f.read(dir, f.HarnessKeys[harness], projectID, harnessItem(harness, projectID))
}

func SetFor(dir, harness, projectID, key string, hosts Hosts) error {
	if harness == "" || projectID == "" || !serverkey.Is(key) {
		return errors.New("keystore: a harness, a project id and a server key are required")
	}
	return update(dir, func(f *file, inFile bool) {
		if f.HarnessKeys[harness] == nil {
			f.HarnessKeys[harness] = map[string]string{}
		}
		f.write(dir, f.HarnessKeys[harness], projectID, harnessItem(harness, projectID), key, inFile)
		f.recordHosts(dir, projectID, key, hosts)
		f.write(dir, f.Keys, projectID, projectItem(projectID), key, inFile)
	})
}

func DeleteHarnessKeys(dir, projectID string) error {
	return update(dir, func(f *file, _ bool) {
		for harness, keys := range f.HarnessKeys {
			if v, ok := keys[projectID]; ok && v == "" {
				f.mark(harnessItem(harness, projectID))
			}
			delete(keys, projectID)
			if len(keys) == 0 {
				delete(f.HarnessKeys, harness)
			}
		}
	})
}

func RetainOnly(dir string, keep []string) error {
	if _, err := os.Stat(path(dir)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return update(dir, func(f *file, _ bool) {
		for id, v := range f.Keys {
			if slices.Contains(keep, id) {
				continue
			}
			if v == "" {
				f.mark(projectItem(id))
			}
			delete(f.Keys, id)
			delete(f.Hosts, id)
		}
		for harness, keys := range f.HarnessKeys {
			for id, v := range keys {
				if v == "" {
					f.mark(harnessItem(harness, id))
				}
			}
			delete(f.HarnessKeys, harness)
		}
	})
}

func Relocate(dir string) error {
	if _, err := os.Stat(path(dir)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return update(dir, func(f *file, inFile bool) {
		f.relocate(dir, f.Keys, projectItem, inFile)
		for harness, keys := range f.HarnessKeys {
			f.relocate(dir, keys, func(id string) string { return harnessItem(harness, id) }, inFile)
		}
	})
}

func (f *file) relocate(dir string, entries map[string]string, item func(id string) string, inFile bool) {
	for id, v := range entries {
		switch {
		case !inFile && v != "":
			if err := secret.Set(dir, item(id), v); err == nil {
				entries[id] = ""
				f.unmark(item(id))
				f.added = append(f.added, item(id))
			} else if secret.MayLand(err) {
				f.mark(item(id))
			}
		case inFile && v == "":
			if key, err := secret.Get(dir, item(id)); err == nil {
				entries[id] = key
				f.mark(item(id))
			}
		}
	}
}

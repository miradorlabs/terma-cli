package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type Preferences struct {
	Auto bool `json:"auto_update"`
}

func LoadPreferences(dir string) (Preferences, error) {
	file, err := config.LoadFile(dir)
	if err != nil {
		return Preferences{}, err
	}
	return Preferences{Auto: file.AutoUpdate == nil || *file.AutoUpdate}, nil
}

func SavePreferences(dir string, p Preferences) error {
	return config.UpdateFile(dir, func(f *config.File) {
		f.AutoUpdate = nil
		if !p.Auto {
			f.AutoUpdate = &p.Auto
		}
	})
}

type Cache struct {
	CheckedAt time.Time `json:"checked_at"`
	Failed    bool      `json:"failed,omitempty"`
	Failures  int       `json:"failures,omitempty"`
	Latest    string    `json:"latest"`
	Published time.Time `json:"published,omitzero"`
	Unbuilt   bool      `json:"unbuilt,omitempty"`
	Current   string    `json:"current,omitempty"`
	Attempt
}

func (c *Cache) Found(rel *Release) {
	_, _, _, err := PickAsset(rel, runtime.GOOS, runtime.GOARCH)
	c.Latest, c.Published, c.Unbuilt = rel.Version(), rel.PublishedAt, errors.Is(err, ErrNotReady)
}

func (c Cache) attempt() Cache {
	return Cache{Attempt: c.Attempt}
}

func Checked(dir, current string, rel *Release) Cache {
	cache := LoadCache(dir).attempt()
	cache.CheckedAt, cache.Current = time.Now(), current
	cache.Found(rel)
	SaveCache(dir, cache)
	return cache
}

func InstalledByHand(dir string) {
	cache := LoadCache(dir)
	cache.byHand()
	SaveCache(dir, cache)
}

const maxRetryWait = time.Hour

func retryAfter(failures int) time.Duration {
	wait := RetryInterval
	for range failures - 1 {
		if wait *= 2; wait >= maxRetryWait {
			return maxRetryWait
		}
	}
	return wait
}

const Dir = "update"

const (
	cacheFile     = "check.json"
	refreshedFile = "refreshed.json"
	lockFile      = "run.lock"
)

func statePath(dir, name string) string { return filepath.Join(dir, Dir, name) }

func LoadCache(dir string) Cache {
	var c Cache
	data, err := os.ReadFile(statePath(dir, cacheFile))
	if err == nil {
		_ = json.Unmarshal(data, &c)
	}
	return c
}

func SaveCache(dir string, c Cache) {
	_ = config.WriteJSON(statePath(dir, cacheFile), c, 0600)
}

type refreshed struct {
	Version string `json:"version"`
}

func NeedsRefresh(dir, version string) bool {
	if !IsRelease(version) {
		return false
	}
	var last refreshed
	if data, err := os.ReadFile(statePath(dir, refreshedFile)); err == nil {
		_ = json.Unmarshal(data, &last)
	}
	return !IsRelease(last.Version) || Newer(last.Version, version)
}

func SaveRefreshed(dir, version string) error {
	if !IsRelease(version) {
		return nil
	}
	return config.WriteJSON(statePath(dir, refreshedFile), refreshed{Version: version}, 0600)
}

func Lock(dir string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(dir, Dir), 0o700); err != nil {
		return nil, err
	}
	return flock.TryLock(statePath(dir, lockFile))
}

func (c *Client) web() string {
	if c.BaseURL != "" {
		return c.base()
	}
	return "https://github.com"
}

func (c *Client) laterTags(ctx context.Context, from string) ([]string, error) {
	var tags []string
	for tag, misses, asked := nextPatch(from), 0, 0; tag != "" && misses < 2 && asked < maxPatchProbes; tag, asked = nextPatch(tag), asked+1 {
		resp, err := c.head(ctx, "/releases/tag/v"+tag)
		switch {
		case err != nil:
			return nil, err
		case resp.StatusCode == http.StatusNotFound:
			misses++
		case resp.StatusCode >= http.StatusBadRequest:
			return nil, fmt.Errorf("github release page: HTTP %d", resp.StatusCode)
		default:
			tags, misses = append(tags, tag), 0
		}
	}
	return tags, nil
}

const maxPatchProbes = 10

func (c *Client) cachedCheck(ctx context.Context, dir, current string, every time.Duration) (Cache, *Release) {
	cache := LoadCache(dir)
	var release *Release
	if cache.Current != "" && cache.Current != current {
		cache = cache.attempt()
	}
	interval := every
	if cache.Failed {
		interval = retryAfter(cache.Failures)
	}
	if time.Since(cache.CheckedAt) >= interval || cache.CheckedAt.After(time.Now()) {
		before := cache
		var err error
		release, err = c.look(ctx, &cache)
		if err != nil && ctx.Err() != nil {
			return before, nil
		}
		cache.CheckedAt, cache.Current, cache.Failed = time.Now(), current, err != nil
		if err != nil {
			cache.Failures++
		} else {
			cache.Failures = 0
		}
		SaveCache(dir, cache)
	}
	return cache, release
}

func (c *Client) look(ctx context.Context, cache *Cache) (*Release, error) {
	fromCache, err := c.lookFromCache(ctx, cache)
	if err != nil {
		return nil, err
	}
	if fromCache {
		tags, err := c.laterTags(ctx, cache.Latest)
		if err != nil {
			return nil, err
		}
		if cache.Unbuilt {
			tags = append([]string{cache.Latest}, tags...)
		}
		for i := len(tags) - 1; i >= 0; i-- {
			ready, err := c.built(ctx, tags[i])
			if err != nil {
				return nil, err
			}
			if ready {
				ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				release, err := c.releaseOf(ctx, tags[i])
				if err != nil {
					return nil, err
				}
				cache.Found(release)
				return release, nil
			}
		}
		if len(tags) > 0 && (cache.Unbuilt || !Newer(c.current(), cache.Latest)) {
			if newest := tags[len(tags)-1]; newest != cache.Latest {
				cache.Latest, cache.Published = newest, time.Time{}
			}
			cache.Unbuilt = true
		}
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	release, err := c.Latest(ctx)
	if err != nil {
		return nil, err
	}
	cache.Found(release)
	return release, nil
}

func (c *Client) lookFromCache(ctx context.Context, cache *Cache) (bool, error) {
	if cache.Failed || !InLine(Line(c.current()), cache.Latest) || cache.Published.IsZero() && !cache.Unbuilt {
		return false, nil
	}
	if cache.Unbuilt || !Newer(c.current(), cache.Latest) {
		return true, nil
	}
	resp, err := c.head(ctx, "/releases/download/v"+cache.Latest+"/"+SignatureName)
	switch {
	case err != nil:
		return false, err
	case resp.StatusCode == http.StatusNotFound:
		cache.Latest, cache.Published, cache.Unbuilt = c.current(), time.Time{}, false
		return false, nil
	case resp.StatusCode >= http.StatusBadRequest:
		return false, fmt.Errorf("github release download: HTTP %d", resp.StatusCode)
	}
	return true, nil
}

func notice(cache Cache, current, method string) string {
	if cache.Unbuilt || !InLine(Line(current), cache.Latest) || !Newer(current, cache.Latest) {
		return ""
	}
	if method == semconv.TermaInstallMethodNix {
		return fmt.Sprintf("A newer terma is available (%s → %s). Update it through your Nix configuration.", current, cache.Latest)
	}
	return fmt.Sprintf("A newer terma is available (%s → %s). Run `terma update`.", current, cache.Latest)
}

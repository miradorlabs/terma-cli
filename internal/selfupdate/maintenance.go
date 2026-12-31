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
)

// Preferences applies to this installation, independently of account profiles.
type Preferences struct {
	Auto bool `json:"auto_update"`
}

// LoadPreferences reads the update choice from config.json under the config directory dir;
// it defaults to automatic updates.
func LoadPreferences(dir string) (Preferences, error) {
	file, err := config.LoadFile(dir)
	if err != nil {
		return Preferences{}, err
	}
	return Preferences{Auto: file.AutoUpdate == nil || *file.AutoUpdate}, nil
}

// SavePreferences records the update choice in config.json under the config directory dir;
// on, the default, is recorded as no choice at all.
func SavePreferences(dir string, p Preferences) error {
	return config.UpdateFile(dir, func(f *config.File) {
		f.AutoUpdate = nil
		if !p.Auto {
			f.AutoUpdate = &p.Auto
		}
	})
}

// Cache records successful checks and failed attempts, avoiding repeated offline waits.
type Cache struct {
	CheckedAt time.Time `json:"checked_at"`
	Failed    bool      `json:"failed,omitempty"`
	// Failures counts the lookups that have failed in a row, which space out the next.
	Failures int    `json:"failures,omitempty"`
	Latest   string `json:"latest"`
	// Published is when Latest was published, for its soak; zero in a check recorded before.
	Published time.Time `json:"published,omitzero"`
	// Unbuilt means Latest was last seen without its files (ErrNotReady): each look asks
	// after them again, and until they are there it is neither installed nor announced.
	Unbuilt bool   `json:"unbuilt,omitempty"`
	Current string `json:"current,omitempty"`
	// Attempt is the last install tried, which outlives what a look found.
	Attempt
}

// Found records rel as the latest release, with whether its files are there yet (Unbuilt):
// every look that fetches a release records it so, `terma update`'s as much as the relay's.
func (c *Cache) Found(rel *Release) {
	_, _, _, err := PickAsset(rel, runtime.GOOS, runtime.GOARCH)
	c.Latest, c.Published, c.Unbuilt = rel.Version(), rel.PublishedAt, errors.Is(err, ErrNotReady)
}

// attempt is the record of the last install tried alone, which outlives what a look found.
func (c Cache) attempt() Cache {
	return Cache{Attempt: c.Attempt}
}

// Checked records in dir a look that `terma update` made for itself, which found rel for a
// terma at current, and returns the record. It keeps the last install tried, as every look
// does: a release held back after a failed install stays so.
func Checked(dir, current string, rel *Release) Cache {
	cache := LoadCache(dir).attempt()
	cache.CheckedAt, cache.Current = time.Now(), current
	cache.Found(rel)
	SaveCache(dir, cache)
	return cache
}

// InstalledByHand records in dir that `terma update` installed a release through its package
// manager: one an interrupted background attempt left installing is not that attempt's to
// claim (Attempt.byHand). An install in place records a check of its own, with no attempt.
func InstalledByHand(dir string) {
	cache := LoadCache(dir)
	cache.byHand()
	SaveCache(dir, cache)
}

// maxRetryWait caps retryAfter: the window GitHub's rate limit resets in, so a machine back
// online after a night's failed lookups still takes a patch within the hour.
const maxRetryWait = time.Hour

// retryAfter is how long a lookup that has failed failures times in a row waits before the
// next: RetryInterval, doubling up to maxRetryWait, so a rate-limited network is not kept so.
func retryAfter(failures int) time.Duration {
	wait := RetryInterval
	for range failures - 1 {
		if wait *= 2; wait >= maxRetryWait {
			return maxRetryWait
		}
	}
	return wait
}

// Dir is the state directory's folder for the update check, the last refresh and their lock.
const Dir = "update"

const (
	cacheFile     = "check.json"
	refreshedFile = "refreshed.json"
	lockFile      = "run.lock"
)

// statePath is name in the update folder under the state directory dir.
func statePath(dir, name string) string { return filepath.Join(dir, Dir, name) }

// LoadCache reads the last check from dir.
func LoadCache(dir string) Cache {
	var c Cache
	data, err := os.ReadFile(statePath(dir, cacheFile))
	if err == nil {
		_ = json.Unmarshal(data, &c)
	}
	return c
}

// SaveCache records a check, creating the state directory when necessary.
func SaveCache(dir string, c Cache) {
	_ = config.WriteJSON(statePath(dir, cacheFile), c, 0600)
}

// refreshed names the release that last rewrote this machine's installed files.
type refreshed struct {
	Version string `json:"version"`
	// Settled are the settings files a cleanup left as they are for good.
	Settled []string `json:"settled,omitempty"`
}

func loadRefreshed(dir string) refreshed {
	var last refreshed
	if data, err := os.ReadFile(statePath(dir, refreshedFile)); err == nil {
		_ = json.Unmarshal(data, &last)
	}
	return last
}

// Settled are the settings files the last SaveRefreshed named.
func Settled(dir string) []string { return loadRefreshed(dir).Settled }

// NeedsRefresh reports whether version is a release newer than the last refresh's; only
// upward, so two builds on PATH never take turns rewriting files.
func NeedsRefresh(dir, version string) bool {
	if !IsRelease(version) {
		return false
	}
	last := loadRefreshed(dir)
	return !IsRelease(last.Version) || Newer(last.Version, version)
}

// SaveRefreshed records version, when it is a release, as the last to refresh this machine,
// and the settings files it settled.
func SaveRefreshed(dir, version string, settled ...string) error {
	if !IsRelease(version) {
		return nil
	}
	return config.WriteJSON(statePath(dir, refreshedFile), refreshed{Version: version, Settled: settled}, 0600)
}

// RefreshedPath is SaveRefreshed's record under the state directory dir.
func RefreshedPath(dir string) string { return statePath(dir, refreshedFile) }

// ForgetRefreshed drops SaveRefreshed's record, so the next command refreshes again.
func ForgetRefreshed(dir string) error {
	if err := os.Remove(statePath(dir, refreshedFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Lock serializes update checks and replacements, failing at once when another holds it.
func Lock(dir string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(dir, Dir), 0o700); err != nil {
		return nil, err
	}
	return flock.TryLock(statePath(dir, lockFile))
}

// web is GitHub's web base for laterTags: BaseURL when set, so one test server answers both.
func (c *Client) web() string {
	if c.BaseURL != "" {
		return c.base()
	}
	return "https://github.com"
}

// laterTags are the patches after from in its line that github.com's release pages show,
// oldest first. It asks the page of each patch tag in turn (0.3.3, 0.3.4, …), going past one
// number nobody released, rather than the latest-release page, which may name a release of a
// later line, never installed (Line). A tag whose release was deleted keeps its page, so a tag
// found is not yet a release to install (look asks after its files). The API answers
// unauthenticated callers 60 times an hour per address, an unchanged answer (304) included,
// which machines sharing an address and checking every few minutes would spend; the pages are
// not held to that published limit, so the frequent check asks them first. An error when a
// page could not be asked or refused.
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

// maxPatchProbes bounds the release pages one look asks (laterTags); a look that reaches it
// goes on from the last patch found at the next.
const maxPatchProbes = 10

// cachedCheck looks for the latest release once every has passed since the last look (after
// failed looks, retryAfter), returning the record and the release when this call fetched it.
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
		// A look its process was stopped during is no look, failed or otherwise.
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

// look asks what the latest release of this terma's line is and records the answer in cache,
// returning the release when it had to be fetched from the API. A look whose last answer is
// complete, and of this line, asks the release pages for later tags first (laterTags), and of
// those, newest first, and of a release that had no files yet, whether its files are there
// (built): it fetches the newest built one alone, so a release costs a machine one lookup
// however long its build waits, and a tag whose release was deleted hides none before it. A
// page or download that refuses is a failed look, which backs off rather than sending every
// machine behind a throttled address on to the rate-limited API.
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
		// Only tags without files: the newest is said to be still building, unless a built
		// release is still to install, which a tag without files never displaces.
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

// lookFromCache reports whether a look may go on from cache's latest release by the release
// pages alone (laterTags): a complete answer of this terma's line, and, while it names a
// built release still to install, one whose signature is still there to download. A release
// deleted since, whose tag and so its page may stay, takes its files with it: it is dropped
// from cache at once, so that even a lookup that then fails never announces it, and looked up
// again. A download that refuses is an error, a failed look, as in built.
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

// notice names a newer release of current's line for the developer to install with `terma
// update`: not one without its files yet, which that could not install either, nor one of a
// later line, which a check by an earlier terma may have recorded.
func notice(cache Cache, current string) string {
	if cache.Unbuilt || !InLine(Line(current), cache.Latest) || !Newer(current, cache.Latest) {
		return ""
	}
	return fmt.Sprintf("A newer terma is available (%s → %s). Run `terma update`.", current, cache.Latest)
}

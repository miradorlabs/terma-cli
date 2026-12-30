package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

func (c *Client) Replaced(exe string) bool {
	if c.Binary == nil {
		return false
	}
	now, err := os.Stat(exe)
	return err != nil || !os.SameFile(now, c.Binary) || now.Size() != c.Binary.Size() || !now.ModTime().Equal(c.Binary.ModTime())
}

func (c *Client) current() string {
	if c.installed != "" {
		return c.installed
	}
	return c.Version
}

func (c *Client) adopt(version, exe string) {
	if info, err := os.Stat(exe); err == nil {
		c.installed, c.Binary = version, info
	}
}

type Outcome struct {
	Installed string
	Notice    string
	Replaced  bool
	Err       error
}

func (c *Client) Auto(ctx context.Context, configDir, stateDir, exe string, progress io.Writer) Outcome {
	return c.auto(ctx, 0, configDir, stateDir, exe, progress)
}

const (
	commandInstallTimeout = time.Minute
	relayInstallTimeout   = downloadLimit + time.Minute
	tapRefreshes          = 3
	upgradeLogFile        = "upgrade.log"
)

func (c *Client) auto(ctx context.Context, every time.Duration, configDir, stateDir, exe string, progress io.Writer) Outcome {
	current := c.current()
	if !IsRelease(current) {
		return Outcome{}
	}
	p, err := LoadPreferences(configDir)
	if err != nil {
		return Outcome{}
	}
	unlock, err := Lock(stateDir)
	if err != nil {
		return Outcome{}
	}
	defer unlock()
	if c.Replaced(exe) {
		return Outcome{Replaced: true}
	}
	cache, rel := c.cachedCheck(ctx, stateDir, current, every)
	install := InstallOf(exe, current)
	if cache.landed(current, install.installedAt()) {
		cache.installed()
		SaveCache(stateDir, cache)
		saveUpdated(stateDir, Updated{At: time.Now(), From: cache.AttemptedBy, To: current, Through: install.through(), Method: install.Method})
	}
	if !p.Auto || c.Binary == nil || cache.Unbuilt || !Newer(current, cache.Latest) || !c.installs(install) ||
		cache.held(cache.Latest, c.Version, time.Now()) || Soaking(current, cache.Latest, cache.Published, time.Now()) {
		return Outcome{Notice: notice(cache, current, install.Method)}
	}
	managed := install.throughHomebrew()
	timeout := relayInstallTimeout
	switch {
	case managed:
		timeout = UpgradeTimeout
	case progress != nil:
		timeout = commandInstallTimeout
	}
	updateCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if rel == nil {
		switch {
		case cache.Failed:
			return Outcome{Notice: notice(cache, current, install.Method)}
		case managed:
			rel = &Release{TagName: "v" + cache.Latest, PublishedAt: cache.Published}
		default:
			if rel, err = c.Latest(updateCtx); err != nil {
				if ctx.Err() == nil {
					cache.CheckedAt, cache.Failed, cache.Failures = time.Now(), true, cache.Failures+1
					SaveCache(stateDir, cache)
				}
				return Outcome{Err: err}
			}
			cache.Found(rel)
		}
	}
	if cache.Unbuilt || !Newer(current, rel.TagName) || Soaking(current, rel.Version(), rel.PublishedAt, time.Now()) {
		SaveCache(stateDir, cache)
		return Outcome{Notice: notice(cache, current, install.Method)}
	}
	if ctx.Err() != nil {
		return Outcome{Notice: notice(cache, current, install.Method)}
	}
	target := rel.Version()
	cache.begin(target, c.Version, time.Now())
	SaveCache(stateDir, cache)
	if progress != nil {
		fmt.Fprintf(progress, "Updating terma %s → %s…\n", current, target)
	}
	installed, err := c.install(updateCtx, install, rel, UpgradeRequest{From: current, To: target,
		Log: statePath(stateDir, upgradeLogFile), RefreshTaps: cache.Retries < tapRefreshes}, progress)
	switch {
	case err == nil && installed == target:
		cache.installed()
	case err == nil:
		cache.behind(install.Manager.Name, installed)
	case errors.Is(err, ErrReplaced):
		cache.failed(err)
	case ctx.Err() != nil:
		cache.stopped(errors.Is(err, errLeftRunning))
	default:
		cache.failed(err)
	}
	SaveCache(stateDir, cache)
	if errors.Is(err, ErrReplaced) {
		return Outcome{Replaced: true}
	}
	if err != nil {
		return Outcome{Err: err}
	}
	cache.Current, cache.CheckedAt = installed, time.Now()
	if installed == target {
		cache.Latest, cache.Published = installed, rel.PublishedAt
	}
	SaveCache(stateDir, cache)
	saveUpdated(stateDir, Updated{At: time.Now(), From: current, To: installed, Through: install.through(), Method: install.Method, Told: progress != nil})
	return Outcome{Installed: installed}
}

func (c *Client) installs(i Install) bool {
	return i.updatable() && (!i.throughHomebrew() || c.RunsHomebrew)
}

func (c *Client) install(ctx context.Context, i Install, rel *Release, r UpgradeRequest, progress io.Writer) (string, error) {
	if !i.throughHomebrew() {
		return c.Apply(ctx, rel, i.Exe, progress)
	}
	upgrade := c.upgrade
	if upgrade == nil {
		upgrade = func(ctx context.Context, m Manager, r UpgradeRequest) (string, error) { return m.Upgrade(ctx, r) }
	}
	installed, err := upgrade(ctx, i.Manager, r)
	if err != nil {
		return "", err
	}
	c.adopt(installed, i.Manager.Terma)
	return installed, nil
}

func (c *Client) Maintain(ctx context.Context, configDir, stateDir, exe string, out io.Writer) {
	o := c.auto(ctx, CommandCheckInterval, configDir, stateDir, exe, out)
	switch {
	case o.Err != nil:
		fmt.Fprintf(out, "Automatic update failed: %v. Run `terma update` to retry.\n", o.Err)
	case o.Installed != "":
		fmt.Fprintf(out, "Updated terma to %s; the next invocation uses it.\n", o.Installed)
	case o.Replaced:
		fmt.Fprintln(out, "terma was updated while this command ran; the next invocation uses the new version.")
	case o.Notice != "":
		fmt.Fprintln(out, o.Notice)
	}
}

package selfupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// Latest fetches the newest stable release in the line this terma runs (Line): never one of a
// later minor or major version, however new, which is not compatible with this one. GitHub's
// own latest release may be of another line, so the latest releases are listed, newest first.
func (c *Client) Latest(ctx context.Context) (*Release, error) {
	line := Line(c.current())
	if line == "" {
		return nil, fmt.Errorf("%w: terma %s names no release line to update within", ErrNoRelease, c.current())
	}
	var releases []Release
	if err := c.api(ctx, "/releases?per_page=30", &releases); err != nil {
		return nil, err
	}
	var newest *Release
	for i := range releases {
		r := &releases[i]
		if r.Draft || r.Prerelease || !InLine(line, r.TagName) {
			continue
		}
		if newest == nil || Newer(newest.TagName, r.TagName) {
			newest = r
		}
	}
	if newest == nil {
		return nil, fmt.Errorf("%w in terma %s.x", ErrNoRelease, line)
	}
	return newest, nil
}

// releaseOf fetches the release of version, which must be a stable release of this terma's
// line: what a look whose release pages showed it asks the API for, rather than the list.
func (c *Client) releaseOf(ctx context.Context, version string) (*Release, error) {
	var rel Release
	if err := c.api(ctx, "/releases/tags/v"+version, &rel); err != nil {
		return nil, err
	}
	if rel.Draft || rel.Prerelease || !InLine(Line(c.current()), rel.TagName) {
		return nil, fmt.Errorf("github releases: %s is not a published release of this line", rel.TagName)
	}
	return &rel, nil
}

// api decodes the API's answer for the repository's path into v; ErrNoRelease when GitHub
// has none.
func (c *Client) api(ctx context.Context, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base()+"/repos/"+Repo+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", userAgentPrefix+c.Version)
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNoRelease
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github releases: HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(v)
}

package selfupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

func (c *Client) Latest(ctx context.Context) (*Release, error) {
	line := Line(c.current())
	if line == "" {
		return nil, fmt.Errorf("%w: terma %s names no release line to update within", ErrNoRelease, c.current())
	}
	for page := 1; page <= maxReleasePages; page++ {
		var releases []Release
		if err := c.api(ctx, fmt.Sprintf("/releases?per_page=%d&page=%d", releasesPerPage, page), &releases); err != nil {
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
		if newest != nil {
			return newest, nil
		}
		if len(releases) < releasesPerPage {
			break
		}
	}
	return nil, fmt.Errorf("%w in terma %s.x", ErrNoRelease, line)
}

const (
	releasesPerPage = 30
	maxReleasePages = 10
)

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

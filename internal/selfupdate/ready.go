package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"time"
)

const checksumsName = "checksums.txt"

var ErrNotReady = errors.New("the release is still being built and signed; try again in a few minutes")

func (c *Client) head(ctx context.Context, path string) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.web()+"/"+Repo+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgentPrefix+c.Version)
	client := c.httpClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	return resp, nil
}

func (c *Client) built(ctx context.Context, version string) (bool, error) {
	for _, name := range []string{SignatureName, checksumsName, AssetName(runtime.GOOS, runtime.GOARCH)} {
		resp, err := c.head(ctx, "/releases/download/v"+version+"/"+name)
		switch {
		case err != nil:
			return false, err
		case resp.StatusCode == http.StatusNotFound:
			return false, nil
		case resp.StatusCode >= http.StatusBadRequest:
			return false, fmt.Errorf("github release download: HTTP %d", resp.StatusCode)
		}
	}
	return true, nil
}

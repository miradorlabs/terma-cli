package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	downloadStall = 30 * time.Second
	downloadLimit = 15 * time.Minute
)

var errInterrupted = errors.New("the update was interrupted")

var errStalled = errors.New("nothing arrived for " + downloadStall.String())

var errOrigin = errors.New("release downloads must come from GitHub over https")

func interrupted(err error) error {
	if errors.Is(err, errOrigin) {
		return err
	}
	return fmt.Errorf("%w (%w)", err, errInterrupted)
}

func (c *Client) get(ctx context.Context, target string) ([]byte, error) {
	return c.getUpTo(ctx, target, maxDownload)
}

func (c *Client) getUpTo(ctx context.Context, target string, limit int64) ([]byte, error) {
	if err := c.checkDownloadOrigin(target); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, downloadLimit)
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	stall := time.AfterFunc(downloadStall, func() { stop(errStalled) })
	defer stall.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgentPrefix+c.Version)
	client := c.httpClient()
	client.Timeout = 0
	resp, err := client.Do(req)
	if err != nil {
		return nil, interrupted(stallOf(ctx, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("download %s: HTTP %d", target, resp.StatusCode)
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout {
			return nil, interrupted(err)
		}
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(moving{resp.Body, stall}, limit))
	if err != nil {
		return nil, interrupted(stallOf(ctx, err))
	}
	return data, nil
}

func stallOf(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), errStalled) {
		return errStalled
	}
	return err
}

type moving struct {
	io.Reader
	stall *time.Timer
}

func (m moving) Read(p []byte) (int, error) {
	n, err := m.Reader.Read(p)
	if n > 0 {
		m.stall.Reset(downloadStall)
	}
	return n, err
}

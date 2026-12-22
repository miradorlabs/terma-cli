package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

const maxCoachGuideResponse = 6*(64<<10) + (8 << 10)

type CoachGuide struct {
	GuideID     string `json:"guide_id"`
	Version     int    `json:"version"`
	FormatMajor int    `json:"format_major"`
	Body        string `json:"body"`
	ETag        string `json:"etag"`
}

func (c *Client) GetCoachGuide(ctx context.Context, etag string) (CoachGuide, bool, error) {
	if c.apiKey != "" {
		return CoachGuide{}, false, errors.New("a coach guide requires a person's sign-in")
	}
	headers := http.Header{}
	if etag != "" {
		headers.Set("If-None-Match", etag)
	}
	var guide CoachGuide
	meta, err := c.do(ctx, dataHost, http.MethodGet, "/v1/coach/guide", nil, headers, nil, limited{out: &guide, max: maxCoachGuideResponse})
	if err != nil {
		return CoachGuide{}, false, err
	}
	if guide.ETag == "" {
		guide.ETag = meta.ETag
	}
	return guide, meta.StatusCode == http.StatusNotModified, nil
}

type limited struct {
	out any
	max int64
}

func (l limited) decode(resp *http.Response) error {
	data, err := io.ReadAll(io.LimitReader(resp.Body, l.max+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > l.max {
		return errors.New("response too large")
	}
	if looksLikeWebPage(resp.Header.Get("Content-Type"), bufio.NewReader(bytes.NewReader(data))) {
		return ErrCaptivePortal
	}
	return json.Unmarshal(data, l.out)
}

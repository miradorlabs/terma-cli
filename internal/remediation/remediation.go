package remediation

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

const Path = "/v1/remediation-campaigns/active?product=PRODUCT_TERMA_AI"

const Timeout = 3 * time.Second

const maxBody = 64 << 10

type Campaign struct {
	ID                   string    `json:"id"`
	Title                string    `json:"title"`
	Message              string    `json:"message"`
	Steps                []string  `json:"steps"`
	MinimumClientVersion string    `json:"minimum_client_version"`
	RequireUserSession   bool      `json:"require_user_session"`
	UpdatedAt            time.Time `json:"updated_at"`
}

var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func Stub() string { return os.Getenv("TERMA_REMEDIATION_STUB") }

func Fetch(ctx context.Context, authURL, version string) (*Campaign, error) {
	if stub := Stub(); stub != "" {
		return decode(strings.NewReader(stub))
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(authURL, "/")+Path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "terma-cli/"+version)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return nil, fmt.Errorf("remediation campaign: %s", resp.Status)
	}
	return decode(io.LimitReader(resp.Body, maxBody))
}

func decode(r io.Reader) (*Campaign, error) {
	var body struct {
		Campaign *Campaign `json:"campaign"`
	}
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return nil, fmt.Errorf("remediation campaign: %w", err)
	}
	c := body.Campaign
	if c == nil {
		return nil, nil
	}
	c.Title, c.Message = printable(c.Title), printable(c.Message)
	steps := c.Steps[:0]
	for _, s := range c.Steps {
		if s = printable(s); s != "" {
			steps = append(steps, s)
		}
	}
	c.Steps = steps
	c.MinimumClientVersion = strings.TrimSpace(c.MinimumClientVersion)
	return c, nil
}

func printable(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s))
}

type Notice struct {
	Campaign                 Campaign
	Local                    string
	Behind, NeedsUserSession bool
	KeyInEnv                 bool
}

func Evaluate(c *Campaign, local string, userSession func() bool) Notice {
	if c == nil {
		return Notice{}
	}
	return Notice{Campaign: *c, Local: local,
		Behind:           selfupdate.Newer(local, c.MinimumClientVersion),
		NeedsUserSession: c.RequireUserSession && !userSession()}
}

func (n Notice) Warn() bool { return n.Behind || n.NeedsUserSession }

func (n Notice) Summary() string {
	minimum := n.Campaign.MinimumClientVersion
	setup := "`terma setup`"
	if n.NeedsUserSession && n.KeyInEnv {
		setup = "`terma setup` with TERMA_API_KEY unset"
	}
	switch {
	case n.Behind && n.NeedsUserSession:
		return fmt.Sprintf("terma %s is older than %s, and this machine is not signed in as you. Run `terma update`, then %s.", n.Local, minimum, setup)
	case n.Behind:
		return fmt.Sprintf("terma %s is older than %s. Run `terma update`, then %s.", n.Local, minimum, setup)
	case n.NeedsUserSession:
		return "This machine is not signed in as you (it uses a server key, or has no sign-in). Run " + setup + "."
	}
	return ""
}

func (n Notice) Lines() []string {
	var lines []string
	for _, l := range []string{n.Campaign.Title, n.Campaign.Message} {
		if l != "" {
			lines = append(lines, l)
		}
	}
	for i, s := range n.Campaign.Steps {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, s))
	}
	return lines
}

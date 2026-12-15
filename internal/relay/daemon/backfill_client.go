package daemon

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

const nudgeTimeout = 2 * time.Second

func NudgeBackfill(ctx context.Context, stateDir string) error {
	token, err := Token(stateDir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, nudgeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+Addr(claim.Dir(stateDir))+"/history/nudge", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: nudgeTimeout}).Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the relay answered %d", resp.StatusCode)
	}
	return nil
}

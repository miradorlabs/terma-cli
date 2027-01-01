package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func CheckIn(ctx context.Context, stateDir string) (ok bool, what string) {
	dir, err := Dir(stateDir)
	if err != nil {
		return false, err.Error()
	}
	token, err := Token(stateDir)
	if err != nil {
		return false, err.Error()
	}
	addr := Addr(dir)
	client := &http.Client{Timeout: 20 * time.Second}
	var resp *http.Response
	wait := 15 * time.Second
	if !Running(dir) {
		if _, service := ServiceInstalled(stateDir); !service {
			wait = 0
		}
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(250 * time.Millisecond) {
		if _, up := RunningRelay(dir); up {
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/heartbeat?reason="+semconv.TermaRelayHeartbeatReasonSetup, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			if resp, err = client.Do(req); err == nil {
				break
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
	}
	if resp == nil {
		if _, up := RunningRelay(dir); !up && Squatted(addr) {
			return false, "another process is listening on " + addr + ", where the relay should; `terma doctor` says what to do"
		}
		return false, "the relay did not answer on " + addr + "; `terma doctor` says why"
	}
	defer resp.Body.Close()
	var body struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body)
	switch {
	case resp.StatusCode == http.StatusOK:
		return true, "this machine reported to your organization"
	case strings.Contains(body.Error, relay.ErrNoKey.Error()):
		return true, "the relay will report once a repository is connected here"
	case body.Error != "":
		return false, "the relay could not reach your organization: " + body.Error
	}
	return false, fmt.Sprintf("the relay answered %d", resp.StatusCode)
}

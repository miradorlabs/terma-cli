package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/statusline"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/ui/style"
)

var statusLineStateDir = hookrun.AgentStateDir(name, "statusline")

type statusLineOptions struct {
	RendererTimeout time.Duration
	Renderer        string
	Shell           string
	CaptureOnly     bool
	Indicator       bool
	OnCapture       func()
}

func indicatorMark() string {
	if seq := style.BrandSequence(); seq != "" {
		return seq + "t" + style.Reset + " "
	}
	return "t "
}

const statusLineMaxInput = 1 << 20

const defaultRendererTimeout = 30 * time.Second

func statusLineRendererTimeout(override time.Duration) time.Duration {
	if override > 0 {
		return override
	}
	if timeout, err := time.ParseDuration(os.Getenv("TERMA_STATUSLINE_TIMEOUT")); err == nil && timeout > 0 {
		return timeout
	}
	return defaultRendererTimeout
}

type statusLinePayload struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	Cwd            string `json:"cwd"`
	Model          struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	} `json:"model"`
	ContextWindow struct {
		ContextWindowSize   *int64   `json:"context_window_size"`
		CompactionThreshold *int64   `json:"compaction_threshold"`
		UsedPercentage      *float64 `json:"used_percentage"`
		CurrentUsage        *struct {
			InputTokens              *int64 `json:"input_tokens"`
			OutputTokens             *int64 `json:"output_tokens"`
			CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
		} `json:"current_usage"`
	} `json:"context_window"`
	RateLimits map[string]struct {
		UsedPercentage *float64 `json:"used_percentage"`
		ResetsAt       *int64   `json:"resets_at"`
	} `json:"rate_limits"`
}

func statusLine(ctx context.Context, env hookrun.Env, opts statusLineOptions) int {
	stdout := env.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := env.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	head, rest := statusline.ReadHead(env.Stdin, statusLineMaxInput)

	renderer := opts.Renderer
	if strings.TrimSpace(renderer) == "" {
		renderer = ""
	}
	if isStatusLineCommand(renderer) {
		env.Logf("status line renderer calls terma itself; ignoring it")
		renderer = ""
	}

	var payload *statusLinePayload
	if rest == nil {
		var p statusLinePayload
		if err := json.Unmarshal(head, &p); err == nil && p.SessionID != "" {
			payload = &p
		} else {
			env.Logf("status line payload not captured: %v", err)
		}
	}
	notice := ""
	if payload != nil && !opts.CaptureOnly {
		notice = coach.RecentNudge(env.StateDir, name, payload.SessionID, env.Time())
	}

	var render *exec.Cmd
	var renderDone chan error
	var renderCtx context.Context
	var drawn bytes.Buffer
	renderOut := stdout
	if opts.Indicator || notice != "" {
		renderOut = &drawn
	}
	if renderer != "" && !opts.CaptureOnly {
		var cancel context.CancelFunc
		renderCtx, cancel = context.WithTimeout(ctx, statusLineRendererTimeout(opts.RendererTimeout))
		defer cancel()
		render, renderDone = statusline.Start(renderCtx, renderer, opts.Shell, env.Cwd, head, rest, renderOut, stderr)
	}

	if payload != nil {
		capturedQuota := captureQuota(env, payload)
		capturedCtx := captureContextObservation(env, payload)
		if (capturedQuota || capturedCtx) && opts.OnCapture != nil {
			opts.OnCapture()
		}
	}

	if render != nil {
		code := statusline.Wait(render, renderDone)
		out := drawn.Bytes()
		if opts.Indicator {
			out = withIndicator(out)
		}
		if renderOut == &drawn {
			_, _ = stdout.Write(withNotice(out, notice))
		}
		if errors.Is(renderCtx.Err(), context.DeadlineExceeded) {
			return 124
		}
		if code < 0 {
			return 1
		}
		return code
	}
	if renderer != "" && !opts.CaptureOnly {
		return 1
	}
	if notice != "" {
		_, _ = stdout.Write(withNotice(nil, notice))
	}
	return 0
}

// withNotice appends the recent coach nudge to the first status line row.
func withNotice(out []byte, notice string) []byte {
	if notice == "" {
		return out
	}
	first, rest, cut := bytes.Cut(out, []byte("\n"))
	var b bytes.Buffer
	b.Write(bytes.TrimRight(first, " "))
	if len(bytes.TrimSpace(first)) > 0 {
		b.WriteString(" · ")
	}
	b.WriteString(notice)
	b.WriteByte('\n')
	if cut {
		b.Write(rest)
	}
	return b.Bytes()
}

func withIndicator(out []byte) []byte {
	mark := indicatorMark()
	if len(out) == 0 {
		return out
	}
	return append([]byte(mark), out...)
}

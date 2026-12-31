package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const historyStatusRead = 3 * time.Second

type historyBackfillStatus struct {
	Profile           string    `json:"profile"`
	Queued            bool      `json:"queued"`
	DesiredState      string    `json:"desired_state,omitempty"`
	State             string    `json:"state"`
	Generation        uint64    `json:"generation,omitempty"`
	WorkerPID         int       `json:"worker_pid,omitempty"`
	WorkerAlive       bool      `json:"worker_alive"`
	SessionsDone      int       `json:"sessions_done"`
	SessionsRemaining int       `json:"sessions_remaining"`
	SessionsFailed    int       `json:"sessions_failed"`
	BytesSent         int64     `json:"bytes_sent"`
	WireBytesSent     int64     `json:"wire_bytes_sent"`
	CurrentRateBps    int64     `json:"current_rate_bps"`
	LastError         string    `json:"last_error,omitempty"`
	NextAttemptAt     time.Time `json:"next_attempt_at,omitzero"`
	UpdatedAt         time.Time `json:"updated_at,omitzero"`

	Refused backfillmeta.Refusal `json:"refused,omitzero"`
}

func (app *App) newHistoryStatusCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show how the background history upload is going",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if app.flags.output != "" {
				format, err := app.resolveFormat()
				if err != nil {
					return err
				}
				switch format {
				case output.FormatJSON:
					asJSON = true
				case output.FormatTable:
				default:
					return fmt.Errorf("history status supports table and json output, not %s", format)
				}
			}
			st, err := app.historyBackfillStatus(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(st)
			}
			renderHistoryStatus(cmd.OutOrStdout(), st)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the status as JSON")
	return cmd
}

func (app *App) historyBackfillStatus(ctx context.Context) (historyBackfillStatus, error) {
	cfg, err := app.historyConfig()
	if err != nil {
		return historyBackfillStatus{}, err
	}
	account, profile := app.profileLane(cfg), cfg.ProfileName
	out := historyBackfillStatus{Profile: profile, State: backfillmeta.StateIdle}
	if _, err := backfillmeta.Root(app.stateDir, account, profile); err != nil {
		return out, nil
	}
	job, found, err := backfillmeta.LoadJob(app.stateDir, account, profile)
	if err != nil {
		return out, err
	}
	if !found || jobSetupChanged(job, cfg, account) {
		return out, nil
	}
	out.Queued, out.DesiredState, out.Generation = job.DesiredState != backfillmeta.DesiredIdle, job.DesiredState, job.Generation
	if !job.Refused.Since.IsZero() {
		out.Refused = job.Refused
	}
	var prev backfillmeta.Status
	if path, err := backfillmeta.DBPath(app.stateDir, account, profile); err == nil {
		rctx, cancel := context.WithTimeout(ctx, historyStatusRead)
		defer cancel()
		prev, _, err = backfillmeta.ReadStatus(rctx, path)
		if err != nil {
			return out, err
		}
	}
	pid := 0
	if prev.Generation == job.Generation && prev.WorkerPID > 0 && procinfo.Alive(prev.WorkerPID) && backfillmeta.LockBusy(app.stateDir, account, profile) {
		pid = prev.WorkerPID
	}
	now := time.Now()
	st := job.DisplayStatus(prev, pid, now)
	out.State, out.WorkerPID, out.WorkerAlive = st.State, st.WorkerPID, st.WorkerPID > 0
	out.SessionsDone, out.SessionsRemaining, out.SessionsFailed = st.SessionsDone, st.SessionsRemaining, st.SessionsFailed
	out.BytesSent, out.WireBytesSent, out.CurrentRateBps = st.BytesSent, st.WireBytesSent, st.CurrentRateBps
	out.LastError, out.UpdatedAt = st.LastError, st.UpdatedAt
	if job.DesiredState == backfillmeta.DesiredRunning && job.NextAttemptAt.After(now) {
		out.NextAttemptAt = job.NextAttemptAt
	}
	return out, nil
}

func renderHistoryStatus(w io.Writer, st historyBackfillStatus) {
	if !st.Queued && st.State == backfillmeta.StateIdle && st.SessionsDone == 0 {
		fmt.Fprintf(w, "No background upload for profile %s. Start one with `terma history upload --background`.\n", st.Profile)
		return
	}
	fmt.Fprintf(w, "Background upload for profile %s: %s\n", st.Profile, st.State)
	fmt.Fprintf(w, "  Sent: %d session(s), %s\n", st.SessionsDone, formatBytes(st.BytesSent))
	if !st.Refused.Since.IsZero() {
		h := doctor.History{Reason: st.Refused.Reason, Profile: st.Profile, Stopped: st.DesiredState == backfillmeta.DesiredPaused, SignIn: st.State == backfillmeta.StatePausedAuth, NextAttempt: st.NextAttemptAt}
		check := h.Check()
		fmt.Fprintf(w, "  Server: %s\n", check.Detail)
		if h.Stopped || h.SignIn {
			defer fmt.Fprintf(w, "%s.\n", strings.ToUpper(check.Fix[:1])+check.Fix[1:])
		}
	}
	if st.SessionsRemaining > 0 {
		fmt.Fprintf(w, "  Remaining: %d session(s)\n", st.SessionsRemaining)
	}
	if st.SessionsFailed > 0 {
		fmt.Fprintf(w, "  Failed: %d session(s)\n", st.SessionsFailed)
	}
	if st.CurrentRateBps > 0 && st.WorkerAlive {
		fmt.Fprintf(w, "  Rate: %s/s\n", formatBytes(st.CurrentRateBps))
	}
	if !st.NextAttemptAt.IsZero() && st.Refused.Since.IsZero() {
		fmt.Fprintf(w, "  Next attempt: %s\n", st.NextAttemptAt.Local().Format(time.RFC1123))
	}
	if st.LastError != "" && st.LastError != st.Refused.Reason {
		fmt.Fprintf(w, "  Last error: %s\n", st.LastError)
	}
	if !st.UpdatedAt.IsZero() {
		fmt.Fprintf(w, "  Updated: %s\n", st.UpdatedAt.Local().Format(time.RFC1123))
	}
	switch st.State {
	case backfillmeta.StatePaused:
		if st.Refused.Since.IsZero() {
			fmt.Fprintln(w, "Resume it with `terma history resume`.")
		}
	case backfillmeta.StatePausedAuth:
		if st.Refused.Since.IsZero() {
			fmt.Fprintln(w, "Sign in again with `terma setup` to continue.")
		}
	}
}

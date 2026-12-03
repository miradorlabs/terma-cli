package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/history"
)

const (
	historyLineStart          = "start"
	historyLineDiscover       = "discover"
	historyLineHoldings       = "holdings"
	historyLinePlan           = "plan"
	historyLineSessionStart   = "session_start"
	historyLineSessionDone    = "session_done"
	historyLineSessionFailed  = "session_failed"
	historyLineSessionSkipped = "session_skipped"
	historyLineProjectBlocked = "project_blocked"
	historyLineSummary        = "summary"
	historyLineError          = "error"
	historyLineRetryWait      = "retry_wait"
)

type historyStreamAgent struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	History     bool   `json:"history"`
	Selected    bool   `json:"selected"`
}

type historyStreamStart struct {
	Type                string               `json:"type"`
	StreamVersion       int                  `json:"stream_version"`
	DryRun              bool                 `json:"dry_run"`
	Since               string               `json:"since"`
	ActiveWindowSeconds int64                `json:"active_window_seconds"`
	Account             historyStreamAccount `json:"account"`
	Agents              []historyStreamAgent `json:"agents"`
}

type historyStreamDiscover struct {
	Type            string         `json:"type"`
	Files           int            `json:"files"`
	SkippedSessions map[string]int `json:"skipped_sessions"`
}

type historyStreamProject struct {
	EnrollmentID string `json:"enrollment_id"`
	ProjectID    string `json:"project_id"`
	ProjectLabel string `json:"project_label"`
}

type historyStreamHoldings struct {
	Type string `json:"type"`
	historyStreamProject
	Sessions int `json:"sessions"`
}

type historyStreamPlan struct {
	Type string `json:"type"`
	history.UploadPlan
}

type historyStreamSession struct {
	Type  string `json:"type"`
	Index int    `json:"index"`
	Total int    `json:"total"`
	historyStreamProject
	SourceSystem string `json:"source_system"`
	SessionID    string `json:"session_id"`
	SourceBytes  int64  `json:"source_bytes"`
	Records      *int   `json:"records,omitempty"`
	SentBytes    *int64 `json:"sent_bytes,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

type historyStreamProjectBlocked struct {
	Type string `json:"type"`
	historyStreamProject
	Phase      string `json:"phase"`
	ReasonCode string `json:"reason_code"`
	Reason     string `json:"reason"`
	Skipped    int    `json:"skipped"`
}

type historyStreamSummary struct {
	Type    string          `json:"type"`
	Summary history.Summary `json:"summary"`
}

type historyStreamFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type historyStreamError struct {
	Type  string               `json:"type"`
	Error historyStreamFailure `json:"error"`
}

type streamWriteReq struct {
	data []byte
	done chan error
}

const (
	historyStreamVersion = 1
	cancelGracePeriod    = 250 * time.Millisecond
)

type streamAfterKey struct{}

type streamAfterFunc func(time.Duration) (<-chan time.Time, func())

func defaultStreamAfter(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

type historyStream struct {
	ctx          context.Context
	w            io.Writer
	onWriteErr   func()
	after        streamAfterFunc
	reqs         chan streamWriteReq
	writerDone   chan struct{}
	started      bool
	finalWritten bool
	gaveUp       bool
	hardErr      error
	err          error
}

func newHistoryStream(ctx context.Context, w io.Writer, onWriteErr func()) *historyStream {
	after := defaultStreamAfter
	if fn, ok := ctx.Value(streamAfterKey{}).(streamAfterFunc); ok && fn != nil {
		after = fn
	}
	s := &historyStream{
		ctx:        ctx,
		w:          w,
		onWriteErr: onWriteErr,
		after:      after,
		reqs:       make(chan streamWriteReq),
		writerDone: make(chan struct{}),
	}
	go s.runWriter()
	return s
}

func (s *historyStream) runWriter() {
	defer close(s.writerDone)
	var writeErr error
	for req := range s.reqs {
		if writeErr != nil {
			req.done <- writeErr
			continue
		}
		n, err := s.w.Write(req.data)
		if err == nil && n != len(req.data) {
			err = io.ErrShortWrite
		}
		if err != nil {
			writeErr = err
		}
		req.done <- err
	}
}

func (s *historyStream) failWrite(err error) {
	if s.hardErr == nil {
		s.hardErr = err
	}
	if s.err == nil {
		s.err = err
	}
	if s.onWriteErr != nil {
		s.onWriteErr()
	}
}

func (s *historyStream) finishWrite(err error) bool {
	if err != nil {
		s.failWrite(err)
		return false
	}
	return true
}

func (s *historyStream) giveUp() {
	s.gaveUp = true
	if s.err == nil {
		s.err = fmt.Errorf("stdout write timed out after cancel: %w", s.ctx.Err())
	}
}

func (s *historyStream) close() {
	close(s.reqs)
	if s.gaveUp {
		return
	}
	<-s.writerDone
}

func encodeStreamLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *historyStream) write(v any, final bool) bool {
	if s.hardErr != nil || (s.gaveUp && !final) {
		return false
	}
	data, err := encodeStreamLine(v)
	if err != nil {
		s.failWrite(err)
		return false
	}
	req := streamWriteReq{data: data, done: make(chan error, 1)}

	var deadline <-chan time.Time
	var stopTimer func()
	startGrace := func() {
		if deadline == nil {
			deadline, stopTimer = s.after(cancelGracePeriod)
		}
	}
	defer func() {
		if stopTimer != nil {
			stopTimer()
		}
	}()

	if s.gaveUp {
		startGrace()
		select {
		case s.reqs <- req:
		default:
			select {
			case s.reqs <- req:
			case <-deadline:
				s.giveUp()
				return false
			}
		}
	} else {
		s.reqs <- req
		if s.ctx.Err() == nil {
			select {
			case err := <-req.done:
				return s.finishWrite(err)
			case <-s.ctx.Done():
				startGrace()
			}
		} else {
			startGrace()
		}
	}

	if err, timedOut := awaitWriteOrGrace(req.done, deadline); timedOut {
		s.giveUp()
		return false
	} else {
		s.gaveUp = false
		if err == nil && s.hardErr == nil {
			s.err = nil
		}
		return s.finishWrite(err)
	}
}

func awaitWriteOrGrace(done <-chan error, deadline <-chan time.Time) (err error, timedOut bool) {
	select {
	case err = <-done:
		return err, false
	default:
	}
	select {
	case err = <-done:
		return err, false
	case <-deadline:
		select {
		case err = <-done:
			return err, false
		default:
			return nil, true
		}
	}
}

func (s *historyStream) start(dryRun bool, since time.Time, activeWindow time.Duration, account historyStreamAccount, reg *agents.Registry, chosen map[string]bool) {
	line := historyStreamStart{
		Type:                historyLineStart,
		StreamVersion:       historyStreamVersion,
		DryRun:              dryRun,
		Since:               since.UTC().Format(time.RFC3339Nano),
		ActiveWindowSeconds: int64(activeWindow / time.Second),
		Account:             account,
		Agents:              []historyStreamAgent{},
	}
	for _, a := range reg.Supported() {
		_, reads := a.(agents.HistorySource)
		line.Agents = append(line.Agents, historyStreamAgent{Name: a.Name(), DisplayName: a.DisplayName(), History: reads, Selected: harnessSelected(chosen, a)})
	}
	s.started = true
	s.write(line, false)
}

func (s *historyStream) progress(ev history.ProgressEvent) {
	project := historyStreamProject{EnrollmentID: ev.EnrollmentID, ProjectID: ev.ProjectID, ProjectLabel: ev.RouteLabel}
	session := func(kind string) historyStreamSession {
		return historyStreamSession{
			Type:                 kind,
			Index:                ev.Overall,
			Total:                ev.OverallTotal,
			historyStreamProject: project,
			SourceSystem:         ev.SourceSystem,
			SessionID:            ev.SessionID,
			SourceBytes:          ev.SourceBytes,
		}
	}
	switch ev.Kind {
	case history.ProgressDiscover:
		skips := ev.Skips
		if skips == nil {
			skips = map[string]int{}
		}
		s.write(historyStreamDiscover{Type: historyLineDiscover, Files: ev.Total, SkippedSessions: skips}, false)
	case history.ProgressHoldings:
		s.write(historyStreamHoldings{Type: historyLineHoldings, historyStreamProject: project, Sessions: ev.Total}, false)
	case history.ProgressPlan:
		if ev.Plan != nil {
			s.write(historyStreamPlan{Type: historyLinePlan, UploadPlan: *ev.Plan}, false)
		}
	case history.ProgressSessionStart:
		s.write(session(historyLineSessionStart), false)
	case history.ProgressSessionDone:
		line := session(historyLineSessionDone)
		line.Records, line.SentBytes = &ev.Records, &ev.Bytes
		s.write(line, false)
	case history.ProgressSessionFailed:
		line := session(historyLineSessionFailed)
		line.Reason = ev.Reason
		s.write(line, false)
	case history.ProgressSessionSkipped:
		line := session(historyLineSessionSkipped)
		line.Reason = ev.SkipReason
		s.write(line, false)
	case history.ProgressRouteBlocked:
		s.write(historyStreamProjectBlocked{Type: historyLineProjectBlocked, historyStreamProject: project, Phase: ev.Phase, ReasonCode: ev.SkipReason, Reason: ev.Reason, Skipped: ev.Skipped}, false)
	case history.ProgressRetryWait:
		if ev.RetryWait != nil {
			s.write(newRetryWaitLine(*ev.RetryWait), false)
		}
	}
}

func (s *historyStream) summary(sum history.Summary) {
	s.finalWritten = s.write(historyStreamSummary{Type: historyLineSummary, Summary: sum}, true)
}

func (s *historyStream) fail(err error) error {
	code, exit := historyErrorOf(err)
	s.finalWritten = s.write(historyStreamError{Type: historyLineError, Error: historyStreamFailure{Code: code, Message: err.Error()}}, true)
	return exitWith(exit)
}

func (s *historyStream) exitError(err error) error {
	if s.ctx.Err() != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		if !s.finalWritten {
			if s.err != nil && errors.Is(s.err, context.Canceled) {
				return s.err
			}
			return s.ctx.Err()
		}
	}
	if s.hardErr != nil {
		return s.hardErr
	}
	if !s.finalWritten {
		if s.err != nil {
			return s.err
		}
		if err != nil {
			return err
		}
		return errors.New("failed to write final stream line")
	}
	return err
}

func (app *App) runHistoryUploadStream(cmd *cobra.Command, args historyUploadArgs) error {
	signalCtx := cmd.Context()
	uploadCtx, cancelUpload := context.WithCancel(signalCtx)
	defer cancelUpload()
	stream := newHistoryStream(signalCtx, cmd.OutOrStdout(), cancelUpload)
	err := app.runHistoryUpload(cmd, uploadCtx, args, stream)
	if _, coded := exitCodeOf(err); err != nil && !coded && !errors.Is(err, context.Canceled) {
		err = stream.fail(err)
	}
	stream.close()
	return stream.exitError(err)
}

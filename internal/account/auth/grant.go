package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

const (
	GrantNoCode           = "grant_no_code"
	GrantBadInput         = "grant_bad_input"
	GrantRejected         = "grant_rejected"
	GrantIdentityMismatch = "grant_identity_mismatch"
)

const GrantTimeout = 2 * time.Minute

const maxGrantLine = 8 << 10

const DesktopLabelSuffix = " (via Terma Desktop)"

func DesktopLabel() string { return DefaultLabel() + DesktopLabelSuffix }

func (c *Credential) ViaDesktop() bool { return strings.HasSuffix(c.Label, DesktopLabelSuffix) }

type GrantError struct {
	Code    string
	Message string
	Err     error
}

func (e *GrantError) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

func (e *GrantError) Unwrap() error { return e.Err }

type GrantIdentity struct {
	UserID string `json:"user_id"`
	OrgID  string `json:"org_id,omitempty"`
}

var grantUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func ReadGrantIdentity(ctx context.Context, in io.Reader, timeout time.Duration) (GrantIdentity, error) {
	line, err := readGrantLine(ctx, in, timeout)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return GrantIdentity{}, ctxErr
		}
		return GrantIdentity{}, &GrantError{Code: GrantBadInput, Message: "Terma Desktop sent no identity line on stdin", Err: err}
	}
	var id GrantIdentity
	if json.Unmarshal(line, &id) != nil || !grantUUID.MatchString(id.UserID) || id.OrgID != "" && !grantUUID.MatchString(id.OrgID) {
		return GrantIdentity{}, &GrantError{Code: GrantBadInput, Message: `the identity line on stdin is not {"user_id":"<uuid>","org_id":"<uuid>"}`}
	}
	id.UserID, id.OrgID = strings.ToLower(id.UserID), strings.ToLower(id.OrgID)
	return id, nil
}

func WriteGrantReused(out io.Writer) error {
	return writeGrantLine(out, struct {
		Reused bool `json:"reused"`
	}{true})
}

type GrantOptions struct {
	Label   string
	In      io.Reader
	Out     io.Writer
	Timeout time.Duration
}

func LoginWithGrant(ctx context.Context, exchanger TokenExchanger, opts GrantOptions) (*Credential, error) {
	pkce, err := NewPKCE()
	if err != nil {
		return nil, err
	}
	request := struct {
		Challenge string `json:"challenge"`
		Label     string `json:"label"`
	}{pkce.Challenge, opts.Label}
	if err := writeGrantLine(opts.Out, request); err != nil {
		return nil, fmt.Errorf("write the grant request: %w", err)
	}
	line, err := readGrantLine(ctx, opts.In, opts.Timeout)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, errGrantLineTooLong):
		return nil, &GrantError{Code: GrantBadInput, Message: "the code line on stdin is too long"}
	default:
		return nil, &GrantError{Code: GrantNoCode, Message: "no code on stdin", Err: err}
	}
	var reply struct {
		Code *string `json:"code"`
	}
	if json.Unmarshal(line, &reply) != nil || reply.Code == nil || strings.TrimSpace(*reply.Code) == "" {
		return nil, &GrantError{Code: GrantBadInput, Message: `the code line on stdin is not {"code":"…"}`}
	}
	cred, err := exchanger.ExchangeDelegatedCode(ctx, *reply.Code, pkce.Verifier)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrNotLoggedIn) {
			err = errors.New(strings.TrimPrefix(err.Error(), ErrNotLoggedIn.Error()+": "))
		}
		return nil, &GrantError{Code: GrantRejected, Message: "Terma did not accept the code from Terma Desktop",
			Err: redacted(err, *reply.Code, pkce.Verifier)}
	}
	return cred, nil
}

func redacted(err error, secrets ...string) error {
	text := err.Error()
	for _, secret := range secrets {
		if secret = strings.TrimSpace(secret); secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	if text == err.Error() {
		return err
	}
	return errors.New(text)
}

func writeGrantLine(out io.Writer, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = out.Write(append(line, '\n'))
	return err
}

var (
	errGrantTimeout     = errors.New("timed out")
	errGrantLineTooLong = fmt.Errorf("a line over %d bytes", maxGrantLine)
)

func readGrantLine(ctx context.Context, in io.Reader, timeout time.Duration) ([]byte, error) {
	if timeout == 0 {
		timeout = GrantTimeout
	}
	type result struct {
		line []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := readLine(in)
		done <- result{line, err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.line, r.err
	case <-timer.C:
		return nil, fmt.Errorf("%w after %s", errGrantTimeout, timeout)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func readLine(in io.Reader) ([]byte, error) {
	var line []byte
	var b [1]byte
	for {
		n, err := in.Read(b[:])
		if n > 0 {
			if b[0] == '\n' {
				return line, nil
			}
			if len(line) == maxGrantLine {
				return nil, errGrantLineTooLong
			}
			line = append(line, b[0])
		}
		switch {
		case errors.Is(err, io.EOF) && len(line) > 0:
			return line, nil
		case err != nil:
			return nil, err
		}
	}
}

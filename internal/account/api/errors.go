package api

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type Error struct {
	StatusCode       int
	Code             string
	Reason           string
	Message          string
	RequestID        string
	RetryAfter       time.Duration
	RetryAfterHeader string

	FromAuthHost bool
	WebPage      bool
}

const (
	ReasonOrgNotAccessible         = "ORG_NOT_ACCESSIBLE"
	ReasonProjectNotFound          = "PROJECT_NOT_FOUND"
	ReasonAuthorizationUnavailable = "AUTHORIZATION_UNAVAILABLE"
	ReasonRefreshSuperseded        = "REFRESH_SUPERSEDED"
	ReasonSignInRetired            = "SIGN_IN_RETIRED"
	ReasonSessionEnded             = "SESSION_ENDED"
	ReasonRefreshReplaced          = "REFRESH_REPLACED"
)

func (e *Error) OrgNotAccessible() bool {
	return e.StatusCode == http.StatusForbidden && e.Reason == ReasonOrgNotAccessible
}

func (e *Error) ProjectNotFound() bool {
	return e.StatusCode == http.StatusForbidden && e.Reason == ReasonProjectNotFound
}

func (e *Error) SignInRetired() bool { return e.Reason == ReasonSignInRetired }

func (e *Error) SessionEnded() bool {
	return e.StatusCode == http.StatusUnauthorized && e.Reason == ReasonSessionEnded
}

func (e *Error) RefreshReplaced() bool {
	return e.StatusCode == http.StatusUnauthorized && e.Reason == ReasonRefreshReplaced
}

func (e *Error) Superseded() bool {
	return e.StatusCode == http.StatusConflict && e.Reason == ReasonRefreshSuperseded
}

func (e *Error) Error() string {
	msg := e.Message
	if e.Code == "INVALID_ARGUMENT" && strings.Contains(msg, "missing X-Mirador-Project header") {
		msg = "Terma is not set up here — run `terma setup` or pass --project"
	}
	switch {
	case e.OrgNotAccessible():
		msg = "you do not have access"
	case e.ProjectNotFound():
		msg = "Terma could not find it"
	}
	msg = gatewayRemedies.Replace(msg)
	switch {
	case msg == "" && e.StatusCode != 0:
		msg = fmt.Sprintf("request failed with status %d", e.StatusCode)
	case msg == "":
		msg = "request failed"
	case e.Code == "" && e.StatusCode != 0:
		msg = fmt.Sprintf("%s (status %d)", msg, e.StatusCode)
	}
	var detail []string
	if e.Code != "" {
		detail = append(detail, e.Code)
	}
	if e.Reason != "" {
		detail = append(detail, e.Reason)
	}
	if e.RequestID != "" {
		detail = append(detail, "request_id="+e.RequestID)
	}
	if len(detail) == 0 {
		return msg
	}
	return fmt.Sprintf("%s (%s)", msg, strings.Join(detail, ", "))
}

var gatewayRemedies = strings.NewReplacer(
	"`mirador login`", "`terma setup`",
	"`mirador project list`", "`terma setup`",
)

func (e *Error) Unauthenticated() bool { return e.StatusCode == http.StatusUnauthorized }

func parseError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	var envelope struct {
		Error struct {
			Code    string           `json:"code"`
			Reason  string           `json:"reason"`
			Message string           `json:"message"`
			Details []map[string]any `json:"details"`
		} `json:"error"`
	}
	apiErr := &Error{StatusCode: resp.StatusCode, RetryAfter: min(retryAfter(resp.Header.Get("Retry-After")), time.Minute), RetryAfterHeader: resp.Header.Get("Retry-After")}
	apiErr.WebPage = sendas.IsWebPage(resp.Header.Get("Content-Type"), body)
	if json.Unmarshal(body, &envelope) == nil && envelope.Error.Message != "" {
		apiErr.Code = envelope.Error.Code
		apiErr.Reason = envelope.Error.Reason
		apiErr.Message = envelope.Error.Message
		for _, detail := range envelope.Error.Details {
			if id, ok := detail["request_id"].(string); ok {
				apiErr.RequestID = id
			}
		}
		return apiErr
	}
	apiErr.Message, _, _ = strings.Cut(strings.TrimSpace(string(body)), "\n")
	if len(apiErr.Message) > maxPlainErrorLen {
		apiErr.Message = apiErr.Message[:maxPlainErrorLen] + "…"
	}
	if apiErr.Message == "" || strings.HasPrefix(apiErr.Message, "<") {
		apiErr.Message = http.StatusText(resp.StatusCode)
	}
	return apiErr
}

func retryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if at, err := http.ParseTime(v); err == nil {
		return max(time.Until(at), 0)
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	return min(time.Duration(n), math.MaxInt64/time.Second) * time.Second
}

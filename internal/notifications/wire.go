package notifications

import (
	"errors"
	"time"
)

const (
	TypeSessionScore    = "session_score"
	TypeSessionInsights = "session_insights"
	TypePromptInsights  = "prompt_insights"
	ForAgent            = "agent"
	ActionAddSkill      = "add_skill"
	ActionUnspecified   = "unspecified"
)

type Cursor struct {
	SessionScore    *time.Time `json:"session_score,omitempty"`
	SessionInsights *time.Time `json:"session_insights,omitempty"`
	PromptInsights  *time.Time `json:"prompt_insights,omitempty"`
}

type Request struct {
	Harness   string  `json:"harness"`
	SessionID string  `json:"session_id"`
	Since     *Cursor `json:"since,omitempty"`
}

type Response struct {
	Notifications []Notification `json:"notifications"`
	NextSince     Cursor         `json:"next_since"`
}

type Notification struct {
	ID              string          `json:"id"`
	Type            string          `json:"type"`
	CreatedAt       time.Time       `json:"created_at"`
	Harness         string          `json:"harness"`
	SessionID       string          `json:"session_id"`
	SessionScore    *Score          `json:"session_score,omitempty"`
	SessionInsights *Insights       `json:"session_insights,omitempty"`
	PromptInsights  *PromptInsights `json:"prompt_insights,omitempty"`
}

type Score struct {
	Score         int32    `json:"score"`
	DoNext        string   `json:"do_next"`
	PreviousScore *float64 `json:"previous_score,omitempty"`
}

type Insights struct {
	Cards []Insight `json:"cards"`
}

type Insight struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Recommendation string `json:"recommendation"`
	Remediation    string `json:"remediation"`
	RemediationFor string `json:"remediation_for"`
	ActionType     string `json:"action_type"`
	Skill          *Skill `json:"skill,omitempty"`
}

type Skill struct {
	Name      string `json:"name"`
	SourceURL string `json:"source_url"`
}

type PromptInsights struct {
	Cards []PromptInsight `json:"cards"`
}

type PromptInsight struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	Tip             string `json:"tip"`
	SuggestedPrompt string `json:"suggested_prompt"`
}

type Refusal int

const (
	Transient Refusal = iota
	Throttled
	Unsupported
	SignedOut
)

type FetchError struct {
	Refusal    Refusal
	RetryAfter time.Duration
	Err        error
}

func (e *FetchError) Error() string { return e.Err.Error() }

func (e *FetchError) Unwrap() error { return e.Err }

func RefusalOf(err error) (Refusal, time.Duration) {
	if fe, ok := errors.AsType[*FetchError](err); ok {
		return fe.Refusal, fe.RetryAfter
	}
	return Transient, 0
}

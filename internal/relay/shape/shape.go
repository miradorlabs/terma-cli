package shape

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type SessionKey struct {
	Attr          string
	Rank          int
	RejectNumeric bool
	Claimed       bool
	Scope         string
}

var (
	SessionID           = SessionKey{Attr: semconv.SessionIDKey, Rank: 10}
	GenAIConversationID = SessionKey{Attr: "gen_ai.conversation.id", Rank: 30}
)

type Correlation struct {
	SessionKeys []SessionKey
	StartEvents []string
}

type Correlator interface {
	Correlation() Correlation
}

type CaptureRules struct {
	PromptFields         []string
	PromptDropFields     []string
	PromptBodyEvents     []string
	ResourcePromptFields []string
	MessageFields        []string
	ToolContentFields    []string
	ToolContentEvents    []string
	Marker               string
	MarkerKeys           []string
	Principal            Principal
	BodyPrefixes         []string
	SafeKeys             []string
	SafePrefixes         []string
	HomeRelativeScopes   []string
	MetricSafeKeys       map[string][]string
}

type Principal struct {
	Scope, Email string
}

func SeatID(scope, email string) string {
	sum := sha256.Sum256([]byte(scope + "\x00" + email))
	return hex.EncodeToString(sum[:])
}

type Capturer interface {
	CaptureRules() CaptureRules
}

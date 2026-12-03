package hermes

import "github.com/miradorlabs/terma-cli/internal/relay/shape"

func (Agent) Correlation() shape.Correlation {
	return shape.Correlation{SessionKeys: []shape.SessionKey{shape.SessionID}}
}

func (Agent) CaptureRules() shape.CaptureRules {
	return shape.CaptureRules{
		PromptBodyEvents: []string{"hermes.user_prompt", "hermes.assistant_response"},
		SafeKeys:         []string{"hermes.turn_id"},
	}
}

var (
	_ shape.Correlator = Agent{}
	_ shape.Capturer   = Agent{}
)

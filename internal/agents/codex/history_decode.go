package codex

import "encoding/json"

type codexRolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

func (p *codexHistoryParser) unknownHistoryItem() {
	if p.onLoss != nil {
		p.onLoss()
	}
}

func (p *codexHistoryParser) decodePayload(raw json.RawMessage, v any) bool {
	err := json.Unmarshal(raw, v)
	if p.onLoss != nil && (err != nil || len(raw) == 0 || raw[0] != '{') {
		p.onLoss()
	}
	return err == nil
}

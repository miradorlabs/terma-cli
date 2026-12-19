package coach

import "github.com/miradorlabs/terma-cli/internal/notifications"

type levelConfig struct {
	allow        map[string]bool
	bigTurn      bool
	bigTurnCalls int
	bigTurnEdits int
	fallback     bool
}

var quietAllowed = map[string]bool{
	kindFail:   true,
	kindLoop:   true,
	kindRevert: true,
}

var levels = map[string]levelConfig{
	notifications.NudgesGuide: {
		bigTurn:      true,
		bigTurnCalls: 1,
		bigTurnEdits: 1,
		fallback:     true,
	},
	notifications.NudgesBalanced: {
		bigTurn:      true,
		bigTurnCalls: 8,
		bigTurnEdits: 3,
	},
	notifications.NudgesQuiet: {
		allow: quietAllowed,
	},
}

func levelFor(name string) levelConfig {
	if lv, ok := levels[name]; ok {
		return lv
	}
	return levels[notifications.NudgesBalanced]
}

func (l levelConfig) allows(kind string) bool {
	if kind == kindCore {
		return true
	}
	if _, ok := kinds[kind]; !ok {
		return false
	}
	return l.allow == nil || l.allow[kind]
}

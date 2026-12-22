package antigravity

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestAntigravityAnswersTheMutePhraseWithANoteInsteadOfCards(t *testing.T) {
	outs := notifyInvocation(t, true, hookruntest.NotifyAccount, `"initialNumSteps":9,"invocationNum":0,"lastUserInput":"terma coach off"`)
	var got antigravityInjection
	if err := json.Unmarshal([]byte(outs[0]), &got); err != nil {
		t.Fatalf("%v: %q", err, outs[0])
	}
	if len(got.InjectSteps) != 1 || !strings.Contains(got.InjectSteps[0].SystemMessage.SystemMessage, "Terma has already handled it") ||
		strings.Contains(got.InjectSteps[0].SystemMessage.SystemMessage, "Terma items") {
		t.Errorf("injected %+v", got)
	}
}

package antigravity

import (
	"encoding/json"
	"testing"
)

func TestObservedCallKeepsAntigravityError(t *testing.T) {
	var in antigravityHookInput
	if err := json.Unmarshal([]byte(`{"conversationId":"c1","error":"command exited with code 2","toolCall":{"name":"run_command","args":{"CommandLine":"go test ./..."}}}`), &in); err != nil {
		t.Fatal(err)
	}
	if c := observedCall(&in, ""); !c.Failed || c.Error != "command exited with code 2" {
		t.Fatalf("call = %+v", c)
	}
}

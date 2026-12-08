package notifications

import (
	"fmt"
	"testing"
	"time"
)

func TestShownKeepsAnUnchangedRunWhileOthersChurn(t *testing.T) {
	dir, s := t.TempDir(), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, Both, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	if err := Deliver(dir, s, acct, []Notification{score("kept", 70, nil, time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, ok := Take(dir, s, acct, Both, at); !ok {
		t.Fatal("did not show the score")
	}
	for i := range 70 {
		run := tips(fmt.Sprintf("tips-%d", i), PromptInsight{Title: "Tip", Tip: fmt.Sprint(i)})
		run.CreatedAt = at.Add(time.Duration(i+1) * time.Second)
		if err := Deliver(dir, s, acct, []Notification{run}); err != nil {
			t.Fatal(err)
		}
		d, ok := Take(dir, s, acct, Both, at)
		if !ok || len(d.IDs) != 1 || d.IDs[0] != run.ID {
			t.Fatalf("prompt %d showed %+v, %v; want only %s", i, d, ok, run.ID)
		}
	}
}

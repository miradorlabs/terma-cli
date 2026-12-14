package notifications

import (
	"fmt"
	"testing"
	"time"
)

func TestFirstPromptAfterProjectSwitchShowsAlreadyDeliveredRun(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	Take(dir, s, acct, at)
	if err := Deliver(dir, s, acct, []Notification{score("run-a", 70, nil, 0)}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, acct, at); !ok || len(d.IDs) != 1 || d.IDs[0] != "run-a" {
		t.Fatalf("project A showed %+v, %v; want run-a", d, ok)
	}
	if err := Deliver(dir, s, moved, []Notification{score("run-b", 80, nil, 0)}); err != nil {
		t.Fatal(err)
	}
	if d, ok := Take(dir, s, moved, at); !ok || len(d.IDs) != 1 || d.IDs[0] != "run-b" {
		t.Fatalf("first prompt in project B showed %+v, %v; want run-b", d, ok)
	}
	if _, ok := Take(dir, s, moved, at); ok {
		t.Error("showed run-b twice")
	}
}

func TestShownKeepsAnUnchangedRunWhileOthersChurn(t *testing.T) {
	dir, s := optedIn(t), Session{Harness: "agent", ID: "sess-1"}
	if _, ok := Take(dir, s, acct, at); ok {
		t.Fatal("a fresh session showed notifications")
	}
	if err := Deliver(dir, s, acct, []Notification{score("kept", 70, nil, time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, ok := Take(dir, s, acct, at); !ok {
		t.Fatal("did not show the score")
	}
	for i := range 70 {
		run := tips(fmt.Sprintf("tips-%d", i), PromptInsight{Title: "Tip", Tip: fmt.Sprint(i)})
		run.CreatedAt = at.Add(time.Duration(i+1) * time.Second)
		if err := Deliver(dir, s, acct, []Notification{run}); err != nil {
			t.Fatal(err)
		}
		d, ok := Take(dir, s, acct, at)
		if !ok || len(d.IDs) != 1 || d.IDs[0] != run.ID {
			t.Fatalf("prompt %d showed %+v, %v; want only %s", i, d, ok, run.ID)
		}
	}
}

package backfillmeta

import "testing"

func TestForGenerationCarriesProgressUntilAJobCompletes(t *testing.T) {
	t.Parallel()
	prev := Status{Generation: 3, State: StateThrottled, SessionsDone: 40, SessionsRemaining: 60, BytesSent: 900, WireBytesSent: 200, WorkerPID: 77}
	if got, current := (Job{Generation: 3}).Status(prev); !current || got.State != StateThrottled || got.WorkerPID != 77 {
		t.Fatalf("same generation = %+v current=%v, want the row as is", got, current)
	}
	got, current := (Job{Generation: 4, FirstGeneration: 3}).Status(prev)
	if current || got.SessionsDone != 40 || got.SessionsRemaining != 60 || got.WireBytesSent != 200 || got.State != "" || got.WorkerPID != 0 {
		t.Fatalf("resumed generation = %+v current=%v, want counters carried without the old state or worker", got, current)
	}
	if got, _ := (Job{Generation: 4, FirstGeneration: 4}).Status(prev); got.SessionsDone != 0 || got.BytesSent != 0 || !got.StartedAt.IsZero() {
		t.Errorf("replacement job inherited unfinished counters: %+v", got)
	}
	prev.State = StateComplete
	if got, _ := (Job{Generation: 4, FirstGeneration: 3}).Status(prev); got.SessionsDone != 0 || got.BytesSent != 0 {
		t.Fatalf("after completion = %+v, want a fresh start", got)
	}
	if !Waiting(StateOffline) || !Waiting(StateThrottled) || Waiting(StateRunning) {
		t.Error("Waiting misclassifies states")
	}
}

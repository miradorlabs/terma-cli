package hookrun

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func lanedHook(t *testing.T, p *pushRepo, signIn string, serverKey, sandboxed bool) (Env, string) {
	t.Helper()
	defer func(f func() int) { t.Cleanup(func() { gitPushPID = f }) }(gitPushPID)
	gitPushPID = func() int { return 0 }
	dir := t.TempDir()
	sp, err := spool.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if serverKey {
		sp.BindNoPerson()
	} else {
		sp.Bind(signIn)
	}
	state := p.stateDir
	if sandboxed {
		if err := os.Mkdir(filepath.Join(dir, spool.EventsFile), 0o700); err != nil {
			t.Fatal(err)
		}
		state = t.TempDir()
		chmodReadOnly(t, state)
	}
	return Env{StateDir: state, Now: time.Now(), Cwd: p.root, Spool: sp, Project: p.project, Policy: hookruntest.Admitting(p.root),
		Account: signIn, ServerKey: serverKey, AwaitPush: func(string) {}}, dir
}

func collect(t *testing.T, p *pushRepo, env Env) {
	t.Helper()
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	env.EmitFor(r, spool.Event{Name: "terma.session.start", SessionID: "s1"})
	env.CaptureObservation(context.Background(), r, Observation{Tool: "fake", Source: "fake", StateDir: "observations", SessionID: "s1", Hook: "stop",
		Attrs: map[string]any{"turn": "t1"}})
	p.git("commit", "-q", "--allow-empty", "-m", "more")
	env.Args = []string{"backup", p.remote}
	env.Stdin = strings.NewReader(pushLine("refs/heads/main", p.sha("HEAD"), "refs/heads/main", p.sha("backup/main")) + "\n")
	if err := PrePush(context.Background(), env); err != nil {
		t.Fatal(err)
	}
}

func written(t *testing.T, p *pushRepo, env Env, dir string) []string {
	t.Helper()
	var out []string
	if info, err := os.Stat(filepath.Join(dir, spool.EventsFile)); err == nil && info.Mode().IsRegular() {
		if evs := hookruntest.Spooled(t, env.Spool); len(evs) > 0 {
			out = append(out, "queued "+hookruntest.Names(evs))
		}
	}
	checkpoints, _ := filepath.Glob(filepath.Join(env.StateDir, "observations", "*.json"))
	for _, path := range checkpoints {
		var state ObservationState
		if data, err := os.ReadFile(path); err != nil || json.Unmarshal(data, &state) != nil || state.Pending != nil {
			out = append(out, path)
		}
	}
	for _, dir := range []string{filepath.Join(env.StateDir, PushesDir), claim.Dir(env.StateDir), filepath.Join(p.root, ".git", project.GitStoreDir)} {
		if entries, _ := os.ReadDir(dir); len(entries) > 0 {
			out = append(out, "wrote in "+dir)
		}
	}
	return out
}

func TestASnapshotDroppedWithNoLaneIsCollectedOnceThereIsOne(t *testing.T) {
	p := newPushRepo(t)
	obs := Observation{Tool: "fake", Source: "fake", StateDir: "observations", SessionID: "s1", Hook: "stop", Attrs: map[string]any{"turn": "t1"}}
	out, outDir := lanedHook(t, p, "", false, false)
	r, err := out.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out.CaptureObservation(context.Background(), r, obs)
	if l, err := spool.ReadLosses(outDir, time.Now()); err != nil || l.Counts[sendas.LostSignedOut] != 1 {
		t.Fatalf("losses = %v, %v; want the signed-out snapshot counted", l.Counts, err)
	}
	in, _ := lanedHook(t, p, "aaaaaaaaaaaaaaaa", false, false)
	in.Now = out.Now.Add(QuotaHeartbeat / 2)
	obs.Attrs = map[string]any{"turn": "t1"}
	in.CaptureObservation(context.Background(), r, obs)
	evs := hookruntest.Spooled(t, in.Spool)
	if len(evs) != 1 || evs[0].Name != semconv.TermaSessionObservationEvent || evs[0].Account != "aaaaaaaaaaaaaaaa" {
		t.Fatalf("queued %s; want the snapshot collected under the sign-in", hookruntest.Names(evs))
	}
}

func TestALostSnapshotAfterACollectionIsCountedAgain(t *testing.T) {
	p := newPushRepo(t)
	obs := func(turn string) Observation {
		return Observation{Tool: "fake", Source: "fake", StateDir: "observations", SessionID: "s1", Hook: "stop", Attrs: map[string]any{"turn": turn}}
	}
	out, outDir := lanedHook(t, p, "", false, false)
	r, err := out.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out.CaptureObservation(context.Background(), r, obs("h"))
	in, _ := lanedHook(t, p, "aaaaaaaaaaaaaaaa", false, false)
	in.Now = out.Now.Add(time.Minute)
	in.CaptureObservation(context.Background(), r, obs("h-prime"))
	if evs := hookruntest.Spooled(t, in.Spool); len(evs) != 1 {
		t.Fatalf("queued %s; want the signed-in snapshot", hookruntest.Names(evs))
	}
	out.Now = out.Now.Add(2 * time.Minute)
	out.CaptureObservation(context.Background(), r, obs("h"))
	if l, err := spool.ReadLosses(outDir, time.Now()); err != nil || l.Counts[sendas.LostSignedOut] != 2 {
		t.Fatalf("losses = %v, %v; want both signed-out snapshots counted", l.Counts, err)
	}
}

func parkedOnly(t *testing.T, store, name string) bool {
	t.Helper()
	entries, err := os.ReadDir(store)
	if err != nil {
		t.Fatal(err)
	}
	parked := false
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.Name(), name):
			parked = true
		case e.Name() != "store.lock":
			t.Logf("also in the store: %s", e.Name())
			return false
		}
	}
	return parked
}

func TestAHookWithNoLaneWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name, signIn, why string
	}{
		{"signed out", "", sendas.LostSignedOut},
		{"unreadable", sendas.AccountUnreadable, sendas.LostUnreadable},
	} {
		for _, sandboxed := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: " sandboxed"}[sandboxed], func(t *testing.T) {
				if why := modeIgnored(); sandboxed && why != "" {
					t.Skip(why)
				}
				p := newPushRepo(t)
				env, dir := lanedHook(t, p, tc.signIn, false, sandboxed)
				collect(t, p, env)
				w := written(t, p, env, dir)
				want := 3
				if sandboxed {
					want = 2
				}
				if sandboxed && tc.why == sendas.LostUnreadable {
					store := filepath.Join(p.root, ".git", project.GitStoreDir)
					if !slices.Equal(w, []string{"wrote in " + store}) || !parkedOnly(t, store, parkedPushes) {
						t.Fatalf("a sandboxed hook that can't read its sign-in %v; want the push parked alone", w)
					}
					w, want = nil, 1
				}
				if len(w) > 0 {
					t.Fatalf("a hook with no lane %v", w)
				}
				l, err := spool.ReadLosses(dir, time.Now())
				if err != nil || l.Counts[tc.why] != want || len(l.Counts) != 1 {
					t.Fatalf("losses = %v, %v; want %d %s", l.Counts, err, want, tc.why)
				}
			})
		}
	}
}

func TestAHookTagsWhatItWritesWithItsLane(t *testing.T) {
	const person = "aaaaaaaaaaaaaaaa"
	for _, serverKey := range []bool{false, true} {
		t.Run(map[bool]string{false: "person", true: "server key"}[serverKey], func(t *testing.T) {
			p := newPushRepo(t)
			signIn := person
			if serverKey {
				signIn = ""
			}
			env, _ := lanedHook(t, p, signIn, serverKey, false)
			collect(t, p, env)
			AwaitPush(context.Background(), env, onlyPush(t, p))
			evs := hookruntest.Spooled(t, env.Spool)
			if len(evs) != 3 {
				t.Fatalf("queued %s; want an event, an observation and a push", hookruntest.Names(evs))
			}
			for _, ev := range evs {
				if ev.Account != signIn || ev.NoPerson != serverKey {
					t.Errorf("%s queued as %q, no person %v", ev.Name, ev.Account, ev.NoPerson)
				}
			}
			wantClaimAccount := person
			if serverKey {
				wantClaimAccount = sendas.NoPersonLane
			}
			if c, ok := claim.Read(p.stateDir, "s1", time.Now()); !ok || c.Account != wantClaimAccount {
				t.Fatalf("claim = %+v, %v; want account %q", c, ok, wantClaimAccount)
			}
			p2 := newPushRepo(t)
			env, _ = lanedHook(t, p2, signIn, serverKey, true)
			r, err := env.Repo(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !env.EmitFor(r, spool.Event{Name: "parked"}) {
				t.Fatal("nothing parked")
			}
			parked := spoolOpen(t)
			parked.Bind("bbbbbbbbbbbbbbbb")
			Env{Spool: parked, Account: "bbbbbbbbbbbbbbbb"}.unpark(r)
			if evs := hookruntest.Spooled(t, parked); len(evs) != 1 || evs[0].Account != signIn || evs[0].NoPerson != serverKey {
				t.Fatalf("unparked %+v; want it in the lane it was parked in", evs)
			}
		})
	}
}

func TestASignInSwitchNeverHandsAsEventsToB(t *testing.T) {
	const a, b = "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"
	p := newPushRepo(t)
	queue := spoolOpen(t)
	queue.Bind(a)
	env := Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Spool: queue, Project: p.project, Policy: hookruntest.Admitting(p.root), Account: a}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	env.EmitFor(r, spool.Event{Name: "as-a"})
	out, _ := lanedHook(t, p, "", false, true)
	out.EmitFor(r, spool.Event{Name: "signed-out"})
	queue.Bind(b)
	env = Env{StateDir: p.stateDir, Now: time.Now(), Cwd: p.root, Spool: queue, Project: p.project, Policy: hookruntest.Admitting(p.root), Account: b}
	r, err = env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	env.EmitFor(r, spool.Event{Name: "as-b"})
	got := map[string]string{}
	for _, ev := range hookruntest.Spooled(t, queue) {
		got[ev.Name] = ev.Account
	}
	if len(got) != 2 || got["as-a"] != a || got["as-b"] != b {
		t.Fatalf("queued %v; want A's under A and only B's own under B", got)
	}
}

func onlyPush(t *testing.T, p *pushRepo) string {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(p.stateDir, PushesDir, "*.json"))
	if len(paths) != 1 {
		t.Fatalf("push records %v", paths)
	}
	return paths[0]
}

func spoolOpen(t *testing.T) *spool.Spool {
	t.Helper()
	s, err := spool.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestASignedOutSnapshotIsCountedOnce(t *testing.T) {
	p := newPushRepo(t)
	env, dir := lanedHook(t, p, "", false, false)
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		env.CaptureObservation(context.Background(), r, Observation{Tool: "fake", Source: "fake", StateDir: "observations", SessionID: "s1", Hook: "stop",
			Attrs: map[string]any{"turn": "t1"}})
	}
	if l, _ := spool.ReadLosses(dir, time.Now()); l.Counts[sendas.LostSignedOut] != 1 {
		t.Fatalf("losses = %v; want the snapshot counted once", l.Counts)
	}
}

func TestAHookWithNoLaneLeavesExistingClaimUntouched(t *testing.T) {
	const accountA = "aaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name, signIn string
	}{
		{"signed out", ""},
		{"unreadable", sendas.AccountUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPushRepo(t)
			inA, _ := lanedHook(t, p, accountA, false, false)
			r, err := inA.Repo(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			inA.EmitFor(r, spool.Event{Name: semconv.TermaSessionStartEvent, SessionID: "s1"})
			before, ok := claim.Read(p.stateDir, "s1", time.Now())
			if !ok || before.Account != accountA || len(before.Placements) != 1 {
				t.Fatalf("initial claim = %+v, %v; want one placement under %s", before, ok, accountA)
			}

			noLane, _ := lanedHook(t, p, tc.signIn, false, false)
			noLane.Now = inA.Now.Add(time.Minute)
			onClaimCalled := false
			noLane.OnClaim = func(string) { onClaimCalled = true }

			noLane.EmitFor(r, spool.Event{Name: semconv.TermaSessionStartEvent, SessionID: "s1"})
			noLane.emitRecord(r, spool.Event{Name: semconv.TermaCommitEvent, SessionID: "s1"}, []string{accountA})
			if tc.signIn == sendas.AccountUnreadable {
				sandboxed, _ := lanedHook(t, p, tc.signIn, false, true)
				sandboxed.StateDir = p.stateDir
				sandboxed.Now = noLane.Now
				sandboxed.OnClaim = noLane.OnClaim
				sandboxed.emitRecord(r, spool.Event{Name: semconv.TermaCommitEvent, SessionID: "s1"}, []string{accountA})
			}
			if ClaimFromPayload(context.Background(), noLane, PayloadSession{ID: "s1", Cwd: p.root}, "claude-code") {
				t.Fatal("ClaimFromPayload claimed with no lane")
			}
			if onClaimCalled {
				t.Fatal("OnClaim ran for a hook with no lane")
			}

			after, ok := claim.Read(p.stateDir, "s1", noLane.Now)
			if !ok || !reflect.DeepEqual(after, before) {
				t.Fatalf("claim changed:\nbefore: %+v\nafter:  %+v", before, after)
			}

			unlisted := t.TempDir()
			if ClaimFromPayload(context.Background(), noLane, PayloadSession{ID: "s1", Cwd: unlisted}, "claude-code") {
				t.Fatal("ClaimFromPayload claimed in an unlisted directory")
			}
			marked, ok := claim.Read(p.stateDir, "s1", noLane.Now)
			if !ok || marked.ProjectID != "" || len(marked.Placements) != 2 {
				t.Fatalf("after unlisted turn with no lane: claim = %+v, %v; want a mark appended", marked, ok)
			}
		})
	}
}

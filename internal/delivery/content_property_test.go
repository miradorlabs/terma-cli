package delivery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func propAllDeliveryEvents() []string {
	var out []string
	for k := range promptContent {
		out = append(out, k)
	}
	for k := range hookContent {
		out = append(out, k)
	}
	for k := range contentFree {
		out = append(out, k)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func propEventKnown(name string) bool {
	return promptContent[name] != nil || hookContent[name] != nil || contentFree[name]
}

func TestDeliveryContentFailClosedAndIdempotenceProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x44454c4956, 0x9988776655443322))
	known := propAllDeliveryEvents()
	admittedRepo := config.Repository{Origin: "github.com/acme/app"}
	otherRepo := config.Repository{Origin: "github.com/other/repo"}
	stateDir := t.TempDir()
	cfgDir := t.TempDir()

	for iter := range 400 {
		prompts := rng.IntN(2) == 1
		toolContent := rng.IntN(2) == 1
		consented := rng.IntN(2) == 1
		collectsNothing := rng.IntN(8) == 0
		globalPol := rng.IntN(2) == 1
		globalEv := rng.IntN(3) == 0
		useUnknown := rng.IntN(5) == 0

		eventName := known[rng.IntN(len(known))]
		if useUnknown {
			eventName = fmt.Sprintf("terma.unknown.event.%d", rng.IntN(100))
		}
		repo := admittedRepo
		if rng.IntN(4) == 0 {
			repo = otherRepo
		} else if globalEv {
			repo = config.Repository{}
		}

		pCanary := fmt.Sprintf("CNRY_DP_%d_%016x", iter, rng.Uint64())
		tArgCanary := fmt.Sprintf("CNRY_DTA_%d_%016x", iter, rng.Uint64())
		tReasonCanary := fmt.Sprintf("CNRY_DTR_%d_%016x", iter, rng.Uint64())
		eCanary := fmt.Sprintf("CNRY_DE_%d_%016x", iter, rng.Uint64())
		rCanary := fmt.Sprintf("CNRY_DR_%d_%016x", iter, rng.Uint64())
		uCanary := fmt.Sprintf("CNRY_DU_%d_%016x", iter, rng.Uint64())

		attrs := map[string]any{
			hookrun.AttrProjectID:             "p1",
			semconv.GenAIMainAgentNameKey:     "fake-agent",
			semconv.UserEmailKey:              eCanary,
			semconv.TermaRepositoryRootKey:    rCanary,
			semconv.TermaMessageTextKey:       pCanary,
			semconv.TermaMessageTruncatedKey:  true,
			semconv.GenAIToolCallArgumentsKey: tArgCanary,
			semconv.TermaApprovalReasonKey:    tReasonCanary,
			"safe.counter":                    iter,
		}
		if useUnknown {
			attrs["unknown.payload"] = uCanary
		}
		origAttrs := maps.Clone(attrs)
		ev := spool.Event{
			Time:       time.Date(2026, 12, 1, 0, 0, iter, 0, time.UTC),
			Repository: repo,
			Name:       eventName,
			SessionID:  fmt.Sprintf("s-%d", iter),
			Global:     globalEv,
			Attrs:      attrs,
		}
		pol := config.Policy{
			Mode:               config.ModeRepo,
			Repositories:       []string{"github.com/acme/app"},
			IncludePrompts:     prompts,
			IncludeToolContent: toolContent,
			CollectsNothing:    collectsNothing,
			ProjectID:          "p1",
			FetchedAt:          time.Now().Add(-time.Minute),
		}
		if globalPol {
			pol.Mode = config.ModeGlobal
		}
		r := Router{
			ConfigDir: cfgDir,
			StateDir:  stateDir,
			Consent:   func(string, hookrun.Consent) bool { return consented },
		}

		out1, ok1 := r.admit(pol, ev)
		if !maps.Equal(ev.Attrs, origAttrs) {
			t.Fatalf("iter %d: admit mutated input event attrs", iter)
		}
		outOut1, okOut1 := r.Outgoing(pol, "p1", ev)
		if !maps.Equal(ev.Attrs, origAttrs) {
			t.Fatalf("iter %d: Outgoing mutated input event attrs", iter)
		}

		if collectsNothing && (ok1 || okOut1) {
			t.Fatalf("iter %d: CollectsNothing admitted event %q", iter, eventName)
		}
		if globalEv && !pol.Global() && (ok1 || okOut1) {
			t.Fatalf("iter %d: global event admitted under non-global policy", iter)
		}
		if !pol.Admits(repo) && okOut1 {
			t.Fatalf("iter %d: unadmitted repo %+v passed Outgoing", iter, repo)
		}
		if pol.Admits(repo) && okOut1 != ok1 {
			t.Fatalf("iter %d: Outgoing=%v differed from admit=%v on admitted repo", iter, okOut1, ok1)
		}
		if useUnknown && (!prompts || !toolContent) && ok1 {
			t.Fatalf("iter %d: unknown event %q admitted when prompts=%v toolContent=%v", iter, eventName, prompts, toolContent)
		}
		if !ok1 {
			continue
		}

		out2, ok2 := r.admit(pol, out1)
		if !ok2 {
			t.Fatalf("iter %d: second admit rejected already-admitted event %q", iter, eventName)
		}
		b1, err := json.Marshal(out1)
		if err != nil {
			t.Fatal(err)
		}
		b2, err := json.Marshal(out2)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b1, b2) {
			t.Fatalf("iter %d: admit not idempotent:\n1=%s\n2=%s", iter, b1, b2)
		}
		if okOut1 {
			outOut2, okOut2 := r.Outgoing(pol, "p1", outOut1)
			if !okOut2 {
				t.Fatalf("iter %d: second Outgoing rejected already-admitted event", iter)
			}
			bo1, _ := json.Marshal(outOut1)
			bo2, _ := json.Marshal(outOut2)
			if !bytes.Equal(bo1, bo2) {
				t.Fatalf("iter %d: Outgoing not idempotent", iter)
			}
		}

		wired1 := wire([]spool.Event{out1})
		wired2 := wire(wired1)
		bw1, err := json.Marshal(attrsOf(wired1[0].Attrs))
		if err != nil {
			t.Fatal(err)
		}
		bw2, err := json.Marshal(attrsOf(wired2[0].Attrs))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(bw1, bw2) {
			t.Fatalf("iter %d: wire not idempotent:\n1=%s\n2=%s", iter, bw1, bw2)
		}
		if _, leakedProj := wired1[0].Attrs[hookrun.AttrProjectID]; leakedProj {
			t.Fatalf("iter %d: wire left internal project attr", iter)
		}

		if (!prompts || !consented) && (eventName == semconv.TermaAssistantMessageEvent || eventName == semconv.TermaSessionTitleEvent) {
			t.Fatalf("iter %d: %s admitted with prompts=%v consented=%v", iter, eventName, prompts, consented)
		}
		if (!toolContent || !consented) && eventName == semconv.TermaToolResultEvent {
			t.Fatalf("iter %d: %s admitted with toolContent=%v consented=%v", iter, eventName, toolContent, consented)
		}
		if (!prompts || !consented) && eventName == semconv.TermaUserMessageEvent {
			if bytes.Contains(bw1, []byte(pCanary)) {
				t.Fatalf("iter %d: prompt canary survived on %s", iter, eventName)
			}
			if _, has := wired1[0].Attrs[semconv.TermaMessageTruncatedKey]; has {
				t.Fatalf("iter %d: message truncated flag survived on %s", iter, eventName)
			}
		}
		if (!toolContent || !consented) && eventName == semconv.TermaToolCallEvent {
			if bytes.Contains(bw1, []byte(tArgCanary)) {
				t.Fatalf("iter %d: tool argument canary survived on %s", iter, eventName)
			}
		}
		if (!toolContent || !consented) && eventName == semconv.TermaApprovalRequestedEvent {
			if bytes.Contains(bw1, []byte(tReasonCanary)) {
				t.Fatalf("iter %d: approval reason canary survived on %s", iter, eventName)
			}
		}
		if (!prompts || !toolContent) && bytes.Contains(bw1, []byte(eCanary)) {
			t.Fatalf("iter %d: user email canary survived when prompts=%v toolContent=%v", iter, prompts, toolContent)
		}
		if !toolContent && bytes.Contains(bw1, []byte(rCanary)) {
			t.Fatalf("iter %d: repository root canary survived when toolContent=false", iter)
		}
		if useUnknown && (!prompts || !toolContent) && bytes.Contains(bw1, []byte(uCanary)) {
			t.Fatalf("iter %d: unknown event canary survived", iter)
		}
	}
}

func FuzzDeliveryContentClassifyAndAdmit(f *testing.F) {
	f.Add(semconv.TermaUserMessageEvent, "github.com/acme/app", "secret", uint8(0))
	f.Add(semconv.TermaToolCallEvent, "github.com/acme/app", "secret", uint8(1))
	f.Add(semconv.TermaAssistantMessageEvent, "github.com/acme/app", "secret", uint8(2))
	f.Add(semconv.TermaToolResultEvent, "github.com/acme/app", "secret", uint8(3))
	f.Add("terma.unclassified.custom", "gitlab.com/org/sub/repo.git", "secret", uint8(4))
	f.Add("", "", "secret", uint8(7))

	f.Fuzz(func(t *testing.T, eventName, origin, secret string, flags uint8) {
		prompts := flags&1 != 0
		toolContent := flags&2 != 0
		consented := flags&4 != 0
		globalEv := flags&8 != 0
		globalPol := flags&16 != 0
		collectsNothing := flags&32 != 0

		rule := ClassifyEventContent(eventName, prompts, toolContent, func() bool { return consented })
		if !propEventKnown(eventName) && (!prompts || !toolContent) && rule.Keep {
			t.Fatalf("unknown event %q kept when prompts=%v toolContent=%v", eventName, prompts, toolContent)
		}
		if rule.Keep && (!prompts || !toolContent) {
			if !slices.Contains(rule.StripKeys, semconv.UserEmailKey) {
				t.Fatalf("kept event %q did not strip %s", eventName, semconv.UserEmailKey)
			}
			if !toolContent && !slices.Contains(rule.StripKeys, semconv.TermaRepositoryRootKey) {
				t.Fatalf("kept event %q did not strip %s when toolContent=false", eventName, semconv.TermaRepositoryRootKey)
			}
		}

		canary := "FUZZ_DLV_" + secret
		pol := config.Policy{
			Mode:               config.ModeRepo,
			Repositories:       []string{"github.com/acme/*"},
			Wildcards:          true,
			IncludePrompts:     prompts,
			IncludeToolContent: toolContent,
			CollectsNothing:    collectsNothing,
			ProjectID:          "p1",
			FetchedAt:          time.Now().Add(-time.Minute),
		}
		if globalPol {
			pol.Mode = config.ModeGlobal
		}
		ev := spool.Event{
			Name:       eventName,
			Repository: config.Repository{Origin: origin},
			Global:     globalEv,
			Attrs: map[string]any{
				hookrun.AttrProjectID:             "p1",
				semconv.UserEmailKey:              canary,
				semconv.TermaRepositoryRootKey:    canary,
				semconv.TermaMessageTextKey:       canary,
				semconv.GenAIToolCallArgumentsKey: canary,
				semconv.TermaApprovalReasonKey:    canary,
			},
		}
		r := Router{Consent: func(string, hookrun.Consent) bool { return consented }}
		out1, ok1 := r.admit(pol, ev)
		if !ok1 {
			return
		}
		out2, ok2 := r.admit(pol, out1)
		if !ok2 {
			t.Fatalf("second admit rejected %q", eventName)
		}
		b1, _ := json.Marshal(out1)
		b2, _ := json.Marshal(out2)
		if !bytes.Equal(b1, b2) {
			t.Fatalf("admit not idempotent for %q", eventName)
		}
		w1 := wire([]spool.Event{out1})
		w2 := wire(w1)
		bw1, _ := json.Marshal(attrsOf(w1[0].Attrs))
		bw2, _ := json.Marshal(attrsOf(w2[0].Attrs))
		if !bytes.Equal(bw1, bw2) {
			t.Fatalf("wire not idempotent for %q", eventName)
		}
		if (!prompts || !toolContent) && out1.Attrs[semconv.UserEmailKey] != nil {
			t.Fatalf("email survived on %q", eventName)
		}
		if !toolContent && out1.Attrs[semconv.TermaRepositoryRootKey] != nil {
			t.Fatalf("repo root survived on %q", eventName)
		}
	})
}

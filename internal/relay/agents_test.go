package relay

import (
	"context"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
)

var (
	testCorrelators = builtin.Agents("").With[shape.Correlator]()
	testCapturers   = builtin.Agents("").With[shape.Capturer]()
	testRules       = compose(testCorrelators, testCapturers)
)

func newRelay(o Options) *Relay {
	o.Correlators, o.Capturers = testCorrelators, testCapturers
	return New(o)
}

func runRelay(tb testing.TB, r *Relay) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	tb.Cleanup(func() { cancel(); <-done })
}

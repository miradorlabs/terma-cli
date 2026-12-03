package cli

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

type termaRun struct {
	within time.Duration
	env    map[string]string
	stdin  io.Reader
}

func within(d time.Duration) termaRun { return termaRun{within: d} }

func (r termaRun) exec(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	for k, v := range r.env {
		t.Setenv(k, v)
	}
	defer func() { testApp.flags = globalFlags{} }()

	ctx := context.Background()
	if r.within > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.within)
		defer cancel()
	}

	root := testApp.NewRootCommand()
	root.PersistentPostRun = nil
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	if r.stdin != nil {
		root.SetIn(r.stdin)
	}
	root.SetArgs(args)
	err = root.ExecuteContext(ctx)
	return out.String(), errOut.String(), err
}

func (r termaRun) combined(t *testing.T, args ...string) (string, error) {
	t.Helper()
	stdout, stderr, err := r.exec(t, args...)
	return stdout + stderr, err
}

func runTerma(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return termaRun{}.combined(t, args...)
}

package agents

import (
	"context"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type Handler = func(context.Context, hookrun.Env) error

type Agent interface {
	Name() string
	DisplayName() string
	Installed(ctx context.Context) bool
	Events() map[string]Handler
	FlushAfter() []string
}

type Present interface {
	Present() bool
}

func Selections(a Agent) []string {
	var out []string
	for _, s := range Surfaces(a) {
		out = append(out, s.Name)
	}
	return out
}

func DisplayNames[A interface{ DisplayName() string }](as []A) string {
	names := make([]string, 0, len(as))
	for _, a := range as {
		names = append(names, a.DisplayName())
	}
	return strings.Join(names, ", ")
}

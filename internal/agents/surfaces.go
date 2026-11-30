package agents

import (
	"context"
)

type Surface struct {
	Name, DisplayName string
	Installed         func(context.Context) bool
}

type Surfaced interface {
	Surfaces() []Surface
}

func Surfaces(a Agent) []Surface {
	if s, ok := a.(Surfaced); ok {
		return s.Surfaces()
	}
	return []Surface{{Name: a.Name(), DisplayName: a.DisplayName(), Installed: a.Installed}}
}

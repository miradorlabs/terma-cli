package globalmode

import (
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func (m Machine) syncCoach(said, then func(string)) {
	if m.StateDir == "" {
		return
	}
	wrote, err := coach.Sync(m.StateDir)
	switch {
	case err != nil:
		then("Terma could not write its coach guide (" + err.Error() + "); hooks use the built-in copy.")
	case wrote:
		said("Terma coach guide written: " + output.TildePath(coach.LivePath(m.StateDir)))
	}
}

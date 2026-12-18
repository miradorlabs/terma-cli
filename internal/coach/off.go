package coach

import (
	"os"

	"github.com/miradorlabs/terma-cli/internal/notifications"
)

const OffEnv = notifications.CoachEnv

func EnvOff(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	return notifications.CoachOffEnv(getenv) != ""
}

package hookmgr

import (
	"strings"
)

func ManagedHookCommand(terma string) func(event string) string {
	return userHookCommand(`"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`").Replace(terma) + `"`)
}

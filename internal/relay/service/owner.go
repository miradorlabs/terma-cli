package service

import (
	"errors"
	"html"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
)

// ErrNotOurs is Remove's for a service that another state directory's setup installed, or that
// does not say which.
var ErrNotOurs = errors.New("it is not shown to be this setup's: another terma setup can have installed it")

var launchdLog = regexp.MustCompile(`<key>StandardOutPath</key><string>([^<]*)</string>`)

// stateDirOf is the state directory of the setup whose definition Launchd or Systemd rendered,
// empty when it does not say: launchd's logs in the relay's directory there, and systemd's unit
// has the environment that places it.
func stateDirOf(goos, def string) string {
	if goos == "darwin" {
		if log := launchdLog.FindStringSubmatch(def); log != nil {
			return filepath.Dir(filepath.Dir(html.UnescapeString(log[1])))
		}
		return ""
	}
	env := map[string]string{}
	for line := range strings.Lines(def) {
		if quoted, ok := strings.CutPrefix(strings.TrimSpace(line), "Environment="); ok {
			pair, _ := strconv.Unquote(quoted)
			key, value, _ := strings.Cut(pair, "=")
			env[key] = value
		}
	}
	return config.StateDirOf(env)
}

func samePath(a, b string) bool { return filepath.Clean(a) == filepath.Clean(b) || sameFile(a, b) }

// startsLauncher reports whether the Run key's value starts the launcher at path.
func startsLauncher(value, path string) bool {
	return strings.HasSuffix(strings.ToLower(value), strings.ToLower(` "`+path+`"`))
}

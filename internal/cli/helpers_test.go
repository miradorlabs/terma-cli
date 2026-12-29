package cli

import (
	"testing"
)

// useConfigDir points testApp, and the agents it registers, at the config directory dir and
// a state directory of its own until the test ends, as Execute does with the ones it
// resolves. The two are kept apart, so state written to the config directory fails a test.
func useConfigDir(t *testing.T, dir string) {
	t.Helper()
	useDirs(t, dir, t.TempDir())
}

// useDirs points testApp at the config directory configDir and the state directory stateDir
// until the test ends.
func useDirs(t *testing.T, configDir, stateDir string) {
	t.Helper()
	prevConfig, prevState := testApp.dir, testApp.stateDir
	testApp.configure(configDir, stateDir)
	t.Cleanup(func() { testApp.configure(prevConfig, prevState) })
}

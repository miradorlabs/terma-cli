//go:build !windows

package tooldiscovery

func osIsRemoteDrive(string) bool {
	return false
}

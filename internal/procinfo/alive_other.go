//go:build !unix && !windows

package procinfo

func processAlive(int) bool { return true }

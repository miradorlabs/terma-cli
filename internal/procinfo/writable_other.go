//go:build !unix && !windows

package procinfo

func WriteDenied(string) bool { return false }

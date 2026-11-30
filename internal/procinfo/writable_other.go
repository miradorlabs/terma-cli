//go:build !unix

package procinfo

func WriteDenied(string) bool { return false }

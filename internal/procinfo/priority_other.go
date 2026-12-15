//go:build !darwin && !linux && !windows

package procinfo

func SetLowPriority() error { return nil }

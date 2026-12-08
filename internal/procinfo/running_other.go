//go:build !darwin

package procinfo

func Running(string) []Process { return nil }

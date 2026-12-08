//go:build !darwin && !linux && !windows

package config

func platformMachineID() string { return "" }

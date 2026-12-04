//go:build !darwin

package procinfo

import "time"

type Process struct {
	PID     int
	Started time.Time
	Env     []string
}

func Running(string) []Process { return nil }

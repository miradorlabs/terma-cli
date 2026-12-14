//go:build soak

package history

import "syscall"

func peakRSSMiB() float64 {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return -1
	}
	return float64(usage.Maxrss) / (1 << 20)
}

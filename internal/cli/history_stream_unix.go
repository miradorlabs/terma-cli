//go:build unix

package cli

import (
	"os/signal"
	"syscall"
)

// ignoreStreamSIGPIPE stops a closed stdout pipe from killing a --json-stream process with
// SIGPIPE (status 141) so stdout writes return EPIPE instead and exitError can keep 130/143
// after a signal or exit 1 otherwise.
func ignoreStreamSIGPIPE() func() {
	signal.Ignore(syscall.SIGPIPE)
	return func() { signal.Reset(syscall.SIGPIPE) }
}

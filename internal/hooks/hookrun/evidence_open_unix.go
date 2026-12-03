//go:build unix

package hookrun

import "syscall"

const EvidenceOpenFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

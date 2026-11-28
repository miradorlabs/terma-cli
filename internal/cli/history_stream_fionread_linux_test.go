//go:build linux

package cli

import "golang.org/x/sys/unix"

// fionreadIoctl is the ioctl request that reports unread bytes buffered in a pipe read end.
const fionreadIoctl = unix.TIOCINQ

//go:build unix && !linux && !darwin && !freebsd

package tooldiscovery

import "golang.org/x/sys/unix"

const dirOpenAccessFlag = unix.O_RDONLY

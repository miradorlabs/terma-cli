//go:build darwin || freebsd

package tooldiscovery

import "golang.org/x/sys/unix"

const dirOpenAccessFlag = unix.O_SEARCH

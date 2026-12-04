//go:build linux

package tooldiscovery

import "golang.org/x/sys/unix"

const dirOpenAccessFlag = unix.O_PATH

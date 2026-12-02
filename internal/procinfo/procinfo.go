package procinfo

import (
	"net/netip"
	"os"
)

const maxDepth = 32

func Ancestors() []int {
	var out []int
	pid := os.Getppid()
	for range maxDepth {
		if pid <= 1 {
			break
		}
		out = append(out, pid)
		next, ok := parentOf(pid)
		if !ok || next == pid {
			break
		}
		pid = next
	}
	return out
}

func FindSender(client, server netip.AddrPort) (pid int, ok bool) {
	if !Supported {
		return 0, false
	}
	return findSender(conn{client: unmapped(client), server: unmapped(server)}, os.Getpid())
}

type conn struct{ client, server netip.AddrPort }

func unmapped(a netip.AddrPort) netip.AddrPort { return netip.AddrPortFrom(a.Addr().Unmap(), a.Port()) }

func (c conn) is(local, remote netip.AddrPort) bool {
	return unmapped(local) == c.client && unmapped(remote) == c.server
}

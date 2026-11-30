//go:build darwin || linux

package procinfo

func findSender(c conn, self int) (int, bool) {
	for _, p := range allPIDs() {
		if p != self && ownsConn(p, c) {
			return eldestOwner(p, c, self), true
		}
	}
	return 0, false
}

func eldestOwner(owner int, c conn, self int) int {
	pid := owner
	for range maxDepth {
		parent, ok := parentOf(pid)
		if !ok || parent <= 1 || parent == pid {
			break
		}
		if parent != self && ownsConn(parent, c) {
			owner = parent
		}
		pid = parent
	}
	return owner
}

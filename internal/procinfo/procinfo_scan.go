//go:build darwin || linux

package procinfo

func findSender(c conn, self int) (int, bool) {
	owns := connMatcher(c)
	if owns == nil {
		return 0, false
	}
	for _, p := range allPIDs() {
		if p != self && owns(p) {
			return eldestOwnerWith(p, owns, self), true
		}
	}
	return 0, false
}

func eldestOwnerWith(owner int, owns func(int) bool, self int) int {
	pid := owner
	for range maxDepth {
		parent, ok := parentOf(pid)
		if !ok || parent <= 1 || parent == pid {
			break
		}
		if parent != self && owns(parent) {
			owner = parent
		}
		pid = parent
	}
	return owner
}

//go:build darwin || linux

package procinfo

func init() {
	ownsConnForTest = func(pid int, c conn) bool {
		owns := connMatcher(c)
		return owns != nil && owns(pid)
	}
	eldestOwnerForTest = func(owner int, c conn, self int) int {
		owns := connMatcher(c)
		if owns == nil {
			return owner
		}
		return eldestOwnerWith(owner, owns, self)
	}
}

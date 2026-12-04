//go:build !unix

package tooldiscovery

import "os"

func openNonBlocking(root *os.Root, rel string) (*os.File, error) {
	return root.Open(rel)
}

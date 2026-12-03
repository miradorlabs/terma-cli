//go:build !unix

package codex

import "os"

func rolloutFileIdentity(st os.FileInfo) string { return "" }

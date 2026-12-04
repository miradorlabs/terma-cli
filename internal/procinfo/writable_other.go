//go:build !unix && !windows

package procinfo

import "os"

func WriteDenied(string) bool { return false }

func DirWriteDenied(*os.File) (bool, error) { return false, nil }

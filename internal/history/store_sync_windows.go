//go:build windows

package history

func syncDirOS(string) error { return errDirSyncUnsupported }

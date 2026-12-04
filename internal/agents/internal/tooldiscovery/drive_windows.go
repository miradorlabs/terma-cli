//go:build windows

package tooldiscovery

import "golang.org/x/sys/windows"

func osIsRemoteDrive(root string) bool {
	ptr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return false
	}
	return windows.GetDriveType(ptr) == windows.DRIVE_REMOTE
}

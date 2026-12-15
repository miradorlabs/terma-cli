//go:build windows

package procinfo

import "golang.org/x/sys/windows"

const processModeBackgroundBegin = 0x00100000

func SetLowPriority() error {
	h := windows.CurrentProcess()
	if err := windows.SetPriorityClass(h, processModeBackgroundBegin); err == nil {
		return nil
	}
	return windows.SetPriorityClass(h, windows.BELOW_NORMAL_PRIORITY_CLASS)
}

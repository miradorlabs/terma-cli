//go:build windows

package procinfo

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	advapi32DLL     = windows.NewLazySystemDLL("advapi32.dll")
	procAccessCheck = advapi32DLL.NewProc("AccessCheck")
)

const (
	dirCreateRights = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_TRAVERSE
	fileAllAccess   = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1FF
)

type genericMapping struct {
	genericRead    uint32
	genericWrite   uint32
	genericExecute uint32
	genericAll     uint32
}

func WriteDenied(dir string) bool {
	if volumeReadOnly(dir) {
		return true
	}
	sd, err := windows.GetNamedSecurityInfo(
		dir,
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	denied, err := checkSecurityDescriptorWrite(sd)
	if err != nil {
		return true
	}
	return denied
}

func DirWriteDenied(f *os.File) (bool, error) {
	if f == nil {
		return false, os.ErrInvalid
	}
	conn, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	var denied bool
	var checkErr error
	if ctrlErr := conn.Control(func(fd uintptr) {
		denied, checkErr = handleWriteDenied(windows.Handle(fd))
	}); ctrlErr != nil {
		return false, ctrlErr
	}
	return denied, checkErr
}

func handleWriteDenied(h windows.Handle) (bool, error) {
	ro, err := volumeReadOnlyHandle(h)
	if err != nil {
		return false, err
	}
	if ro {
		return true, nil
	}
	sd, err := windows.GetSecurityInfo(
		h,
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return true, nil
		}
		if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
			return false, nil
		}
		return false, err
	}
	return checkSecurityDescriptorWrite(sd)
}

func checkSecurityDescriptorWrite(sd *windows.SECURITY_DESCRIPTOR) (bool, error) {
	if sd == nil {
		return false, nil
	}
	var procToken windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &procToken); err != nil {
		return false, err
	}
	defer func() { _ = procToken.Close() }()
	var impToken windows.Token
	if err := windows.DuplicateTokenEx(procToken, windows.TOKEN_QUERY, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &impToken); err != nil {
		return false, err
	}
	defer func() { _ = impToken.Close() }()
	mapping := genericMapping{
		genericRead:    windows.FILE_GENERIC_READ,
		genericWrite:   windows.FILE_GENERIC_WRITE,
		genericExecute: windows.FILE_GENERIC_EXECUTE,
		genericAll:     fileAllAccess,
	}
	privBuf := make([]byte, 64)
	privLen := uint32(len(privBuf))
	var granted uint32
	var status uint32
	r1, _, callErr := procAccessCheck.Call(
		uintptr(unsafe.Pointer(sd)),
		uintptr(impToken),
		uintptr(dirCreateRights),
		uintptr(unsafe.Pointer(&mapping)),
		uintptr(unsafe.Pointer(&privBuf[0])),
		uintptr(unsafe.Pointer(&privLen)),
		uintptr(unsafe.Pointer(&granted)),
		uintptr(unsafe.Pointer(&status)),
	)
	if r1 == 0 && errors.Is(callErr, windows.ERROR_INSUFFICIENT_BUFFER) && privLen > 0 {
		privBuf = make([]byte, privLen)
		r1, _, callErr = procAccessCheck.Call(
			uintptr(unsafe.Pointer(sd)),
			uintptr(impToken),
			uintptr(dirCreateRights),
			uintptr(unsafe.Pointer(&mapping)),
			uintptr(unsafe.Pointer(&privBuf[0])),
			uintptr(unsafe.Pointer(&privLen)),
			uintptr(unsafe.Pointer(&granted)),
			uintptr(unsafe.Pointer(&status)),
		)
	}
	if r1 == 0 {
		if callErr != nil && !errors.Is(callErr, windows.ERROR_SUCCESS) {
			return false, callErr
		}
		return false, errors.New("AccessCheck failed")
	}
	return status == 0 || (granted&dirCreateRights) != dirCreateRights, nil
}

func volumeReadOnlyHandle(h windows.Handle) (bool, error) {
	var fsFlags uint32
	if err := windows.GetVolumeInformationByHandle(h, nil, 0, nil, nil, &fsFlags, nil, 0); err != nil {
		if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
			return false, nil
		}
		return false, err
	}
	return fsFlags&windows.FILE_READ_ONLY_VOLUME != 0, nil
}

func volumeReadOnly(dir string) bool {
	vol := filepath.VolumeName(dir)
	if vol == "" {
		return false
	}
	rootPtr, err := windows.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return false
	}
	var fsFlags uint32
	if err := windows.GetVolumeInformation(rootPtr, nil, 0, nil, nil, &fsFlags, nil, 0); err != nil {
		return false
	}
	return fsFlags&windows.FILE_READ_ONLY_VOLUME != 0
}

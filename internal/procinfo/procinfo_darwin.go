package procinfo

import (
	"encoding/binary"
	"net/netip"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const Supported = true

func parentOf(pid int) (int, bool) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || kp == nil {
		return 0, false
	}
	return int(kp.Eproc.Ppid), true
}

func commandOf(pid int) string {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return ""
	}
	return commandFromProcArgs(raw)
}

func commandFromProcArgs(raw []byte) string {
	if len(raw) < 4 {
		return ""
	}
	argc := int(int32(binary.LittleEndian.Uint32(raw)))
	_, rest, ok := strings.Cut(string(raw[4:]), "\x00")
	if !ok || argc <= 0 {
		return ""
	}
	args := strings.Split(strings.TrimLeft(rest, "\x00"), "\x00")
	return strings.TrimSpace(strings.Join(args[:min(argc, len(args))], " "))
}

const (
	sysProcInfo          = 336
	procInfoCallListPIDs = 1
	procAllPIDs          = 1
	procInfoCallPIDInfo  = 2
	procInfoCallFDInfo   = 3
	procPIDListFDs       = 1
	procPIDFDSocketInfo  = 3
	proxFDTypeSocket     = 2
	procFDInfoSize       = 8
	socketFDInfoSize     = 792
	offSocketKind        = 256
	offForeignPort       = 264
	offLocalPort         = 268
	offVFlag             = 288
	offForeignAddr       = 296
	offLocalAddr         = 312
	iniIPv4              = 0x1
	sockInfoTCP          = 2
	maxFDsPerProcess     = 4096
	procPIDPathInfo      = 11
	procPIDPathMaxSize   = 4096
)

func procInfo(callnum, pid, flavor int, arg uint64, buf []byte) (int, bool) {
	n, ok := procInfoCall(callnum, pid, flavor, arg, buf)
	if !ok || n <= 0 {
		return 0, false
	}
	return n, true
}

func procInfoCall(callnum, pid, flavor int, arg uint64, buf []byte) (int, bool) {
	if len(buf) == 0 {
		return 0, false
	}
	n, _, errno := syscall.Syscall6(sysProcInfo, uintptr(callnum), uintptr(pid), uintptr(flavor), uintptr(arg), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if errno != 0 {
		return 0, false
	}
	return int(n), true
}

func executableOf(pid int) (Executable, bool) {
	buf := make([]byte, procPIDPathMaxSize)
	if _, ok := procInfoCall(procInfoCallPIDInfo, pid, procPIDPathInfo, 0, buf); !ok {
		return Executable{}, false
	}
	path, _, _ := strings.Cut(string(buf), "\x00")
	if !filepath.IsAbs(path) {
		return Executable{}, false
	}
	return Executable{Path: path, Run: path}, true
}

func connMatcher(c conn) func(int) bool {
	fds := make([]byte, procFDInfoSize*maxFDsPerProcess)
	info := make([]byte, socketFDInfoSize)
	return func(pid int) bool {
		n, ok := procInfo(procInfoCallPIDInfo, pid, procPIDListFDs, 0, fds)
		if !ok {
			return false
		}
		for i := 0; i+procFDInfoSize <= n; i += procFDInfoSize {
			fd := int32(binary.LittleEndian.Uint32(fds[i:]))
			if binary.LittleEndian.Uint32(fds[i+4:]) != proxFDTypeSocket {
				continue
			}
			if m, ok := procInfo(procInfoCallFDInfo, pid, procPIDFDSocketInfo, uint64(fd), info); !ok || m < offLocalAddr+16 {
				continue
			}
			if binary.LittleEndian.Uint32(info[offSocketKind:]) != sockInfoTCP {
				continue
			}
			end := func(addrOff, portOff int) netip.AddrPort {
				raw := binary.LittleEndian.Uint32(info[portOff:])
				port := uint16(raw>>8) | uint16(raw<<8)
				a := [16]byte(info[addrOff : addrOff+16])
				if info[offVFlag]&iniIPv4 != 0 {
					return netip.AddrPortFrom(netip.AddrFrom4([4]byte(a[12:])), port)
				}
				return netip.AddrPortFrom(netip.AddrFrom16(a), port)
			}
			if c.is(end(offLocalAddr, offLocalPort), end(offForeignAddr, offForeignPort)) {
				return true
			}
		}
		return false
	}
}

func allPIDs() []int {
	buf := make([]byte, 4*16384)
	n, ok := procInfo(procInfoCallListPIDs, procAllPIDs, 0, 0, buf)
	if !ok {
		return nil
	}
	var out []int
	for i := 0; i+4 <= n; i += 4 {
		if pid := int(int32(binary.LittleEndian.Uint32(buf[i:]))); pid > 1 {
			out = append(out, pid)
		}
	}
	return out
}

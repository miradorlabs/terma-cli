package procinfo

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func parentOf(pid int) (int, bool) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, false
	}
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	fields := strings.Fields(s[i+1:])
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	return ppid, err == nil
}

func commandOf(pid int) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(string(data), "\x00", " "))
}

const Supported = true

func connMatcher(c conn) func(int) bool {
	inodes := connInodes(c)
	if len(inodes) == 0 {
		return nil
	}
	return func(pid int) bool {
		dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
		fds, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		for _, fd := range fds {
			if link, err := os.Readlink(filepath.Join(dir, fd.Name())); err == nil && inodes[link] {
				return true
			}
		}
		return false
	}
}

func connInodes(c conn) map[string]bool {
	return connInodesFrom(c, "/proc/net/tcp", "/proc/net/tcp6")
}

func connInodesFrom(c conn, tcp4Path, tcp6Path string) map[string]bool {
	c = conn{client: unmapped(c.client), server: unmapped(c.server)}
	var v4Pair, v6Pair []byte
	if c.client.Addr().Is4() && c.server.Addr().Is4() {
		v4Pair = formatProcPair(c.client, c.server, false)
		v6Pair = formatProcPair(c.client, c.server, true)
	} else if c.client.Addr().Is6() && c.server.Addr().Is6() {
		v6Pair = formatProcPair(c.client, c.server, true)
	}
	var inodes map[string]bool
	scan := func(table string, target []byte) {
		if len(target) == 0 {
			return
		}
		f, err := os.Open(table)
		if err != nil {
			return
		}
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		sc.Scan()
		for sc.Scan() {
			line := sc.Bytes()
			if !bytes.Contains(line, target) {
				continue
			}
			fields := bytes.Fields(line)
			if len(fields) <= 9 || bytes.Equal(fields[9], []byte("0")) {
				continue
			}
			local, lok := procAddr(string(fields[1]))
			remote, rok := procAddr(string(fields[2]))
			if lok && rok && c.is(local, remote) {
				if inodes == nil {
					inodes = map[string]bool{}
				}
				inodes["socket:["+string(fields[9])+"]"] = true
			}
		}
	}
	scan(tcp4Path, v4Pair)
	scan(tcp6Path, v6Pair)
	return inodes
}

func formatProcPair(local, remote netip.AddrPort, ipv6 bool) []byte {
	a := formatProcAddr(local, ipv6)
	b := formatProcAddr(remote, ipv6)
	out := make([]byte, 0, len(a)+1+len(b))
	out = append(out, a...)
	out = append(out, ' ')
	out = append(out, b...)
	return out
}

func formatProcAddr(ap netip.AddrPort, ipv6 bool) []byte {
	var raw []byte
	if ipv6 {
		a16 := ap.Addr().As16()
		raw = a16[:]
	} else {
		a4 := ap.Addr().As4()
		raw = a4[:]
	}
	var swapped [16]byte
	for i := 0; i < len(raw); i += 4 {
		binary.BigEndian.PutUint32(swapped[i:], binary.NativeEndian.Uint32(raw[i:]))
	}
	const hexDigits = "0123456789ABCDEF"
	out := make([]byte, len(raw)*2+5)
	for i, b := range swapped[:len(raw)] {
		out[i*2] = hexDigits[b>>4]
		out[i*2+1] = hexDigits[b&0x0f]
	}
	p := ap.Port()
	base := len(raw) * 2
	out[base] = ':'
	out[base+1] = hexDigits[(p>>12)&0x0f]
	out[base+2] = hexDigits[(p>>8)&0x0f]
	out[base+3] = hexDigits[(p>>4)&0x0f]
	out[base+4] = hexDigits[p&0x0f]
	return out
}

func allPIDs() []int {
	entries, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && pid > 1 {
			out = append(out, pid)
		}
	}
	return out
}

func procAddr(s string) (netip.AddrPort, bool) {
	hexAddr, hexPort, ok := strings.Cut(s, ":")
	raw, err := hex.DecodeString(hexAddr)
	port, perr := strconv.ParseUint(hexPort, 16, 16)
	if !ok || err != nil || perr != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(raw[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	addr, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(addr, uint16(port)), true
}

const deletedSuffix = " (deleted)"

func executableOf(pid int) (Executable, bool) {
	exe := filepath.Join("/proc", strconv.Itoa(pid), "exe")
	link, err := os.Readlink(exe)
	if err != nil {
		return Executable{}, false
	}
	path, deleted := strings.CutSuffix(link, deletedSuffix)
	if !filepath.IsAbs(path) {
		return Executable{}, false
	}
	if deleted {
		return Executable{Path: path, Run: exe}, true
	}
	return Executable{Path: path, Run: path}, true
}

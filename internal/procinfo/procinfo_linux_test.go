package procinfo

import (
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestExecutableOfARemovedFile(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep here")
	}
	copied := filepath.Join(t.TempDir(), "agy")
	copyFile(t, sleep, copied)
	child := exec.Command(copied, "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if err := os.Remove(copied); err != nil {
		t.Fatal(err)
	}
	got, ok := ExecutableOf(child.Process.Pid)
	if !ok {
		t.Fatal("ExecutableOf could not tell a removed file's process")
	}
	want := Executable{Path: copied, Run: filepath.Join("/proc", strconv.Itoa(child.Process.Pid), "exe")}
	if got != want {
		t.Fatalf("ExecutableOf = %+v, want %+v", got, want)
	}
	if _, err := os.Stat(got.Run); err != nil {
		t.Fatalf("the running file cannot be reached: %v", err)
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFormatProcAddrRoundTrip(t *testing.T) {
	t.Parallel()
	cases := []struct {
		ap   netip.AddrPort
		ipv6 bool
	}{
		{netip.MustParseAddrPort("127.0.0.1:4318"), false},
		{netip.MustParseAddrPort("10.20.30.40:65535"), false},
		{netip.MustParseAddrPort("0.0.0.0:0"), false},
		{netip.MustParseAddrPort("127.0.0.1:4318"), true},
		{netip.MustParseAddrPort("[::1]:4318"), true},
		{netip.MustParseAddrPort("[2001:db8::1]:8080"), true},
	}
	for _, tc := range cases {
		formatted := string(formatProcAddr(tc.ap, tc.ipv6))
		if formatted != strings.ToUpper(formatted) {
			t.Errorf("formatProcAddr(%v, %v) = %q, want uppercase hex", tc.ap, tc.ipv6, formatted)
		}
		got, ok := procAddr(formatted)
		if !ok {
			t.Fatalf("procAddr(%q) failed", formatted)
		}
		if unmapped(got) != unmapped(tc.ap) {
			t.Errorf("round-trip(%v, ipv6=%v): got %v via %q", tc.ap, tc.ipv6, got, formatted)
		}
	}
}

func TestConnInodesFromTableEdgeCases(t *testing.T) {
	t.Parallel()
	client4 := netip.MustParseAddrPort("127.0.0.1:50001")
	server4 := netip.MustParseAddrPort("127.0.0.1:4318")
	client6 := netip.MustParseAddrPort("[::1]:50002")
	server6 := netip.MustParseAddrPort("[::1]:4318")
	other4 := netip.MustParseAddrPort("127.0.0.1:59999")

	row := func(slot int, local, remote netip.AddrPort, ipv6 bool, inode string) string {
		return "   " + strconv.Itoa(slot) + ": " +
			string(formatProcPair(local, remote, ipv6)) +
			" 01 00000000:00000000 00:00000000 00000000  1000        0 " + inode + " 1 0000000000000000 20 4 30 10 -1\n"
	}

	dir := t.TempDir()
	tcp4Path := filepath.Join(dir, "tcp")
	tcp6Path := filepath.Join(dir, "tcp6")

	tcp4Content := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		row(0, other4, server4, false, "11111") +
		row(1, server4, client4, false, "22222") +
		row(2, client4, server4, false, "0") +
		"   3: " + string(formatProcPair(client4, server4, false)) + " 01 short\n" +
		row(4, client4, server4, false, "33333") +
		row(5, client4, server4, false, "44444")
	tcp6Content := "  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		row(0, client4, server4, true, "55555") +
		row(1, server6, client6, true, "66666") +
		row(2, client6, server6, true, "77777") +
		row(3, client6, server6, true, "0")
	if err := os.WriteFile(tcp4Path, []byte(tcp4Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tcp6Path, []byte(tcp6Content), 0o600); err != nil {
		t.Fatal(err)
	}

	got4 := connInodesFrom(conn{client: client4, server: server4}, tcp4Path, tcp6Path)
	for _, want := range []string{"socket:[33333]", "socket:[44444]", "socket:[55555]"} {
		if !got4[want] {
			t.Errorf("v4 lookup missing %s in %v", want, got4)
		}
	}
	for _, bad := range []string{"socket:[0]", "socket:[11111]", "socket:[22222]"} {
		if got4[bad] {
			t.Errorf("v4 lookup unexpectedly included %s in %v", bad, got4)
		}
	}
	if len(got4) != 3 {
		t.Errorf("v4 lookup len = %d (%v), want 3", len(got4), got4)
	}

	mapped4 := netip.AddrPortFrom(netip.AddrFrom16(client4.Addr().As16()), client4.Port())
	gotMapped := connInodesFrom(conn{client: mapped4, server: server4}, tcp4Path, tcp6Path)
	if len(gotMapped) != 3 {
		t.Errorf("mapped v4 lookup = %v, want 3 inodes", gotMapped)
	}

	got6 := connInodesFrom(conn{client: client6, server: server6}, tcp4Path, tcp6Path)
	if len(got6) != 1 || !got6["socket:[77777]"] {
		t.Errorf("v6 lookup = %v, want only socket:[77777]", got6)
	}

	gotMissing := connInodesFrom(conn{client: client4, server: server4}, filepath.Join(dir, "missing"), tcp6Path)
	if len(gotMissing) != 1 || !gotMissing["socket:[55555]"] {
		t.Errorf("missing tcp4 lookup = %v, want socket:[55555] from tcp6", gotMissing)
	}

	if gotMixed := connInodesFrom(conn{client: client4, server: server6}, tcp4Path, tcp6Path); len(gotMixed) != 0 {
		t.Errorf("mixed v4/v6 lookup = %v, want empty", gotMixed)
	}
}

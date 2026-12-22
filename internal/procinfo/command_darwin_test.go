package procinfo

import "testing"

func TestCommandFromProcArgs(t *testing.T) {
	for raw, want := range map[string]string{
		"\x02\x00\x00\x00/bin/tool\x00\x00\x00tool\x00run\x00HOME=/x\x00": "tool run",
		"\x05\x00\x00\x00/bin/tool\x00tool\x00run":                        "tool run",
		"\x00\x00\x00\x00/bin/tool\x00tool\x00":                           "",
		"\x01\x00\x00\x00/bin/tool":                                       "",
		"\x01":                                                            "",
	} {
		if got := commandFromProcArgs([]byte(raw)); got != want {
			t.Errorf("%q: got %q, want %q", raw, got, want)
		}
	}
}

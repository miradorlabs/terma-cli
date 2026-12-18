package winpath

import "testing"

func TestStripExtended(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`\\?\C:\repo`:         `C:\repo`,
		`//?/C:/repo`:         `C:/repo`,
		`\\?\UNC\srv\share\x`: `\\srv\share\x`,
		`\\?\unc\srv\share\x`: `\\srv\share\x`,
		`//?/UNC/srv/share/x`: `//srv/share/x`,
		`C:\repo`:             `C:\repo`,
		`/home/jo/repo`:       `/home/jo/repo`,
		`\\srv\share`:         `\\srv\share`,
		"":                    "",
	} {
		if got := StripExtended(in); got != want {
			t.Errorf("StripExtended(%q) = %q, want %q", in, got, want)
		}
	}
}

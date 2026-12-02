package procinfo

import (
	"runtime"
	"testing"
)

func TestIsNixStorePathFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		goos, path string
		want       bool
	}{
		{"linux", "/nix/store/0123abc-terma-1.0.0/bin/terma", true},
		{"darwin", "/nix/store/0123abc-terma-1.0.0/bin/terma", true},
		{"freebsd", "/nix/store/0123abc-terma", true},
		{"linux", "/nix/store/../store/0123abc-terma/bin/terma", true},
		{"linux", "//nix//store//0123abc-terma/bin/terma", true},
		{"linux", "/nix/store", false},
		{"linux", "/nix/store/", false},
		{"linux", "/nix/store/..", false},
		{"linux", "/nix/storefront/0123abc-terma", false},
		{"linux", "/home/dev/.nix-profile/bin/terma", false},
		{"linux", "/etc/profiles/per-user/dev/bin/terma", false},
		{"linux", "nix/store/0123abc-terma", false},
		{"linux", "", false},
		{"windows", "/nix/store/0123abc-terma/bin/terma", false},
		{"windows", `C:\nix\store\0123abc-terma\bin\terma.exe`, false},
	} {
		if got := IsNixStorePathFor(tc.goos, tc.path); got != tc.want {
			t.Errorf("IsNixStorePathFor(%s, %q) = %v, want %v", tc.goos, tc.path, got, tc.want)
		}
	}
	if got := IsNixStorePath("/nix/store/0123abc-terma/bin/terma"); got != (runtime.GOOS != "windows") {
		t.Errorf("IsNixStorePath on %s = %v", runtime.GOOS, got)
	}
}

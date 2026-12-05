package procinfo

import (
	"encoding/binary"
	"slices"
	"strings"
	"testing"
)

func procArgs2(argc uint32, parts ...string) []byte {
	raw := binary.LittleEndian.AppendUint32(nil, argc)
	return append(raw, strings.Join(parts, "\x00")...)
}

func TestParseProcArgs2(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		want []string
	}{
		{"padded exec path, argv, env", procArgs2(2, "/bin/codex", "", "", "codex", "app-server", "HOME=/Users/a", "CODEX_HOME=/x", "", ""), []string{"HOME=/Users/a", "CODEX_HOME=/x"}},
		{"no env", procArgs2(1, "/bin/codex", "", "codex", "", ""), nil},
		{"truncated after argv", procArgs2(3, "/bin/codex", "", "codex", "a"), nil},
		{"too short", []byte{1, 0}, nil},
		{"empty", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseProcArgs2(tc.raw); !slices.Equal(got, tc.want) {
				t.Fatalf("parseProcArgs2 = %q, want %q", got, tc.want)
			}
		})
	}
}

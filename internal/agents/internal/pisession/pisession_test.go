package pisession

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const hdr = `{"type":"session","version":3,"id":"s1","timestamp":"2026-11-27T15:00:00Z","cwd":"/w","parentSession":"/p.jsonl"}`

func write(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInspectTellsTheHarnesses(t *testing.T) {
	pad := `{"type":"label","id":"l","parentId":null}`
	cases := map[string]struct {
		lines []string
		full  bool
		want  Dialect
	}{
		"pi model change":       {[]string{hdr, `{"type":"model_change","id":"m","provider":"p","modelId":"m"}`}, false, DialectPi},
		"omp model change":      {[]string{hdr, `{"type":"model_change","id":"m","model":"p/m"}`}, false, DialectOMP},
		"header only":           {[]string{hdr}, true, DialectUnknown},
		"pi session_info":       {[]string{hdr, pad, `{"type":"session_info","id":"n","name":"x"}`}, false, DialectPi},
		"pi assistant":          {[]string{hdr, `{"type":"message","id":"a","message":{"role":"assistant","durationMs":3,"usage":{}}}`}, false, DialectPi},
		"pi nested calls":       {[]string{hdr, `{"type":"message","id":"t","message":{"role":"toolResult","nestedCalls":{"calls":[]}}}`}, false, DialectPi},
		"pi compaction":         {[]string{hdr, `{"type":"compaction","id":"k","usage":{}}`}, false, DialectPi},
		"omp assistant":         {[]string{hdr, `{"type":"message","id":"a","message":{"role":"assistant","duration":3,"durationMs":3}}`}, false, DialectOMP},
		"omp runtime":           {[]string{hdr, `{"type":"session_init","id":"i","runtime":{"version":"19"}}`}, false, DialectOMP},
		"omp header key":        {[]string{`{"type":"session","id":"s1","title":"t"}`}, false, DialectOMP},
		"omp title slot":        {[]string{`{"type":"title","title":"t"}`, hdr}, false, DialectOMP},
		"omp compaction":        {[]string{hdr, `{"type":"compaction","id":"k","tokensAfter":3}`}, false, DialectOMP},
		"late conflict":         {[]string{hdr, `{"type":"model_change","id":"m","modelId":"m"}`, pad, `{"type":"model_usage","id":"u"}`}, true, DialectConflict},
		"fast path stops first": {[]string{hdr, `{"type":"model_change","id":"m","modelId":"m"}`, `{"type":"model_usage","id":"u"}`}, false, DialectPi},
		"oversized line skipped": {[]string{hdr, `{"type":"message","id":"x","message":{"role":"assistant","rawStopReason":"` + strings.Repeat("a", maxLineBytes) + `"}}`,
			`{"type":"model_change","id":"m","model":"p/m"}`}, false, DialectOMP},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			info, err := Inspect(write(t, tc.lines...), tc.full)
			if err != nil {
				t.Fatal(err)
			}
			if info.Dialect != tc.want {
				t.Errorf("dialect = %v, want %v", info.Dialect, tc.want)
			}
		})
	}
}

func TestInspectReadsTheHeaderAsOMPDid(t *testing.T) {
	info, err := Inspect(write(t, `{"type":"title","title":"t"}`, `{"type":"session","id":"s2","cwd":"/w","parentSession":"/p","continuationOf":"c"}`), false)
	if err != nil || info.Header.ID != "s2" || info.Header.ParentSession != "/p" || info.Header.ContinuationOf != "c" || info.Header.Cwd != "/w" {
		t.Errorf("header = %+v, %v", info.Header, err)
	}
	big := `{"type":"session","id":"s3","cwd":"/w","pad":"` + strings.Repeat("a", 300<<10) + `"}`
	if h, err := ReadHeader(write(t, big)); err != nil || h.ID != "s3" {
		t.Errorf("a 300 KiB header: %+v, %v", h, err)
	}
	if _, err := Inspect(write(t, `{"type":"title","title":"`+strings.Repeat("a", 1<<20)+`"}`, hdr), false); !errors.Is(err, ErrHeaderTooLarge) {
		t.Errorf("a first line past 1 MiB: %v", err)
	}
	if h, err := ReadHeader(write(t, `not json`)); err != nil || h.Type != "" {
		t.Errorf("no header: %+v, %v", h, err)
	}
	if _, err := Inspect(filepath.Join(t.TempDir(), "missing.jsonl"), false); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
}

func TestReadLineBounded(t *testing.T) {
	r := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 200)+"\nshort\nlast"), 16)
	line, over, err := ReadLineBounded(r, 100)
	if line != nil || !over || err != nil {
		t.Errorf("long: %q %v %v", line, over, err)
	}
	if line, over, err = ReadLineBounded(r, 100); string(line) != "short\n" || over || err != nil {
		t.Errorf("short: %q %v %v", line, over, err)
	}
	if line, _, err = ReadLineBounded(r, 100); string(line) != "last" || err == nil {
		t.Errorf("last: %q %v", line, err)
	}
}

func TestRoots(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{envAgentDir, envSessionDir, envConfigDir, "XDG_DATA_HOME"} {
		t.Setenv(k, "")
	}
	pi, err := PiSessionRoots()
	if err != nil || len(pi) != 1 || pi[0].Dir != filepath.Join(home, ".pi", "agent", "sessions") || pi[0].Flat {
		t.Errorf("default pi roots = %+v, %v", pi, err)
	}
	omp, _ := OMPSessionRoots()
	if len(omp) != 1 || omp[0].Dir != filepath.Join(home, ".omp", "agent", "sessions") {
		t.Errorf("default omp roots = %+v", omp)
	}
	if Overlaps(pi[0].Dir, omp) {
		t.Errorf("default roots overlap")
	}

	_ = os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755)
	_ = os.WriteFile(filepath.Join(home, ".pi", "agent", "settings.json"), []byte(`{"sessionDir":"~/s"}`), 0o600)
	pi, _ = PiSessionRoots()
	if len(pi) != 2 || pi[0].Dir != filepath.Join(home, "s") || !pi[0].Flat || pi[0].Shared {
		t.Errorf("settings sessionDir = %+v", pi)
	}
	t.Setenv(envSessionDir, "~/env")
	pi, _ = PiSessionRoots()
	if len(pi) != 2 || pi[0].Dir != filepath.Join(home, "env") || !pi[0].Shared {
		t.Errorf("env session dir wins over settings and is shared = %+v", pi)
	}

	t.Setenv(envAgentDir, filepath.Join(home, "shared"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "xdg"))
	pi, _ = PiSessionRoots()
	omp, _ = OMPSessionRoots()
	proj := filepath.Join(home, "shared", "sessions", "--w--")
	if len(omp) != 1 || !Overlaps(proj, pi) || !IsOMPProjectDir(proj, omp) || IsOMPProjectDir(omp[0].Dir, omp) {
		t.Errorf("shared agent dir: pi %+v omp %+v", pi, omp)
	}
	t.Setenv(envAgentDir, "")
	t.Setenv(envConfigDir, ".custom")
	omp, _ = OMPSessionRoots()
	if len(omp) != 2 || omp[0].Dir != filepath.Join(home, ".custom", "agent", "sessions") || omp[1].Dir != filepath.Join(home, "xdg", "omp", "sessions") {
		t.Errorf("PI_CONFIG_DIR and XDG = %+v", omp)
	}
	if ExpandTilde("~") != home || ExpandTilde("~x") != "~x" {
		t.Errorf("ExpandTilde")
	}
}

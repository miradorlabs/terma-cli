package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type release struct {
	dir       string
	checksums string
}

func newRelease(t *testing.T) release {
	t.Helper()
	dir := t.TempDir()
	var lines []string
	for _, name := range []string{"terma_Darwin_arm64.tar.gz", "terma_Darwin_x86_64.tar.gz", "terma_Linux_arm64.tar.gz", "terma_Linux_x86_64.tar.gz", "terma_Windows_x86_64.zip"} {
		body := []byte("archive " + name)
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		lines = append(lines, hex.EncodeToString(sum[:])+"  "+name)
	}
	checksums := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(checksums, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return release{dir: dir, checksums: checksums}
}

func generate(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	err := run(args, &out)
	return out.String(), err
}

func readSources(t *testing.T, path string) sources {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s sources
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestGeneratesAllFourPlatforms(t *testing.T) {
	r := newRelease(t)
	out := filepath.Join(t.TempDir(), "nix", "sources.json")
	if _, err := generate(t, "-tag", "v0.4.0", "-checksums", r.checksums, "-dist", r.dir, "-out", out); err != nil {
		t.Fatal(err)
	}
	s := readSources(t, out)
	if s.Version != "0.4.0" || s.Tag != "v0.4.0" || len(s.Platforms) != 4 {
		t.Fatalf("got %+v", s)
	}
	for system, name := range archives {
		got := s.Platforms[system]
		body := []byte("archive " + name)
		sum := sha256.Sum256(body)
		if want := "https://github.com/miradorlabs/terma-cli/releases/download/v0.4.0/" + name; got.URL != want {
			t.Errorf("%s url %q, want %q", system, got.URL, want)
		}
		if want := sri(sum[:]); got.Hash != want {
			t.Errorf("%s hash %q, want %q", system, got.Hash, want)
		}
	}
	first, _ := os.ReadFile(out)
	if _, err := generate(t, "-tag", "v0.4.0", "-checksums", r.checksums, "-dist", r.dir, "-out", out); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(out)
	if string(first) != string(second) || !strings.HasSuffix(string(first), "}\n") {
		t.Fatalf("output is not deterministic:\n%s\n%s", first, second)
	}
}

func TestSRIVectors(t *testing.T) {
	for _, c := range []struct{ hex, want string }{
		{"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "sha256-47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU="},
		{"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", "sha256-ungWv48Bz+pBQUDeXa4iI7ADYaOWF3qctBD/YfIAFa0="},
	} {
		sum, err := hex.DecodeString(c.hex)
		if err != nil {
			t.Fatal(err)
		}
		if got := sri(sum); got != c.want {
			t.Errorf("sri(%s) = %s, want %s", c.hex, got, c.want)
		}
	}
}

func TestChecksArchivesOnDisk(t *testing.T) {
	r := newRelease(t)
	out := filepath.Join(t.TempDir(), "sources.json")
	if err := os.WriteFile(filepath.Join(r.dir, "terma_Linux_arm64.tar.gz"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := generate(t, "-tag", "v0.4.0", "-checksums", r.checksums, "-dist", r.dir, "-out", out); err == nil || !strings.Contains(err.Error(), "terma_Linux_arm64.tar.gz does not match") {
		t.Fatalf("tampered archive: %v", err)
	}
	if err := os.Remove(filepath.Join(r.dir, "terma_Linux_arm64.tar.gz")); err != nil {
		t.Fatal(err)
	}
	if _, err := generate(t, "-tag", "v0.4.0", "-checksums", r.checksums, "-dist", r.dir, "-out", out); err == nil || !os.IsNotExist(err) {
		t.Fatalf("missing archive: %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("a failed run wrote sources.json")
	}
	if _, err := generate(t, "-tag", "v0.4.0", "-checksums", r.checksums, "-out", out); err != nil {
		t.Fatalf("without -dist the archives are not read: %v", err)
	}
}

func TestUpdatesAnExistingFile(t *testing.T) {
	r := newRelease(t)
	path := filepath.Join(t.TempDir(), "sources.json")
	if _, err := generate(t, "-tag", "v0.4.0", "-checksums", r.checksums, "-out", path); err != nil {
		t.Fatal(err)
	}
	if _, err := generate(t, "-tag", "v0.4.1", "-checksums", r.checksums, "-existing", path, "-out", path); err != nil {
		t.Fatal(err)
	}
	if s := readSources(t, path); s.Tag != "v0.4.1" || s.Version != "0.4.1" {
		t.Fatalf("upgrade wrote %+v", s)
	}
	if err := os.WriteFile(path, []byte(`{"version":"0.4.1","tag":"v0.4.1","platforms":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := generate(t, "-tag", "v0.4.1", "-checksums", r.checksums, "-existing", path, "-out", path); err != nil {
		t.Fatalf("same version: %v", err)
	}
	if s := readSources(t, path); len(s.Platforms) != 4 {
		t.Fatalf("same version was not rewritten: %+v", s)
	}
	missing := filepath.Join(t.TempDir(), "absent.json")
	if _, err := generate(t, "-tag", "v0.4.0", "-checksums", r.checksums, "-existing", missing, "-out", missing); err != nil {
		t.Fatalf("no existing file: %v", err)
	}
}

func TestOlderTags(t *testing.T) {
	r := newRelease(t)
	path := filepath.Join(t.TempDir(), "sources.json")
	if _, err := generate(t, "-tag", "v0.5.0", "-checksums", r.checksums, "-out", path); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if _, err := generate(t, "-tag", "v0.4.9", "-checksums", r.checksums, "-existing", path, "-out", path); err == nil || !strings.Contains(err.Error(), "newer than v0.4.9") {
		t.Fatalf("downgrade: %v", err)
	}
	out, err := generate(t, "-tag", "v0.4.9", "-checksums", r.checksums, "-existing", path, "-skip-older", "-out", path)
	if err != nil || !strings.Contains(out, "left unchanged") {
		t.Fatalf("skip older: %q, %v", out, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("skip older changed the file:\n%s", after)
	}
}

func TestRejectsBadInput(t *testing.T) {
	r := newRelease(t)
	out := filepath.Join(t.TempDir(), "sources.json")
	full, err := os.ReadFile(r.checksums)
	if err != nil {
		t.Fatal(err)
	}
	write := func(body string) string {
		p := filepath.Join(t.TempDir(), "checksums.txt")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var withoutDarwin []string
	for line := range strings.SplitSeq(string(full), "\n") {
		if !strings.Contains(line, "Darwin_x86_64") {
			withoutDarwin = append(withoutDarwin, line)
		}
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-tag", "v0.4.0", "-checksums", write(strings.Join(withoutDarwin, "\n")), "-out", out}, "does not list terma_Darwin_x86_64.tar.gz"},
		{[]string{"-tag", "v0.4.0", "-checksums", write("zz  terma_Linux_x86_64.tar.gz\n"), "-out", out}, "no SHA-256 digest"},
		{[]string{"-tag", "v0.4.0", "-checksums", write("abc\n"), "-out", out}, "malformed line"},
		{[]string{"-tag", "v0.4.0", "-checksums", write(string(full) + strings.SplitN(string(full), "\n", 2)[0] + "\n"), "-out", out}, "twice"},
		{[]string{"-tag", "0.4.0", "-checksums", r.checksums, "-out", out}, "not a release tag"},
		{[]string{"-tag", "v0.4", "-checksums", r.checksums, "-out", out}, "not a release tag"},
		{[]string{"-tag", "v0.4.0-rc.1", "-checksums", r.checksums, "-out", out}, "prerelease"},
		{[]string{"-tag", "v0.4.0+build", "-checksums", r.checksums, "-out", out}, "prerelease"},
		{[]string{"-tag", "v0.4.0", "-out", out}, "usage"},
		{[]string{"-tag", "v0.4.0", "-checksums", r.checksums, "-out", out, "extra"}, "unexpected arguments"},
	} {
		if _, err := generate(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("a rejected run wrote sources.json")
	}
}

func TestPrereleaseWhenAllowed(t *testing.T) {
	r := newRelease(t)
	for _, tag := range []string{"v0.0.0-ci", "v0.4.0-rc.1", "v0.4.0+build"} {
		out := filepath.Join(t.TempDir(), "sources.json")
		if _, err := generate(t, "-tag", tag, "-allow-prerelease", "-checksums", r.checksums, "-dist", r.dir, "-out", out); err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		if s := readSources(t, out); s.Tag != tag || s.Version != strings.TrimPrefix(tag, "v") {
			t.Fatalf("%s wrote %+v", tag, s)
		}
	}
}

func TestCustomBaseURL(t *testing.T) {
	r := newRelease(t)
	out := filepath.Join(t.TempDir(), "sources.json")
	base := "http://127.0.0.1:8080/miradorlabs/terma-cli/releases/download/"
	if _, err := generate(t, "-tag", "v0.4.0", "-checksums", r.checksums, "-base-url", base, "-out", out); err != nil {
		t.Fatal(err)
	}
	s := readSources(t, out)
	for system, name := range archives {
		if want := fmt.Sprintf("%sv0.4.0/%s", base, name); s.Platforms[system].URL != want {
			t.Errorf("%s url %q, want %q", system, s.Platforms[system].URL, want)
		}
	}
}

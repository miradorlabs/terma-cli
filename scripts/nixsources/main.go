package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

const defaultBaseURL = "https://github.com/miradorlabs/terma-cli/releases/download"

var archives = map[string]string{
	"x86_64-linux":   "terma_Linux_x86_64.tar.gz",
	"aarch64-linux":  "terma_Linux_arm64.tar.gz",
	"x86_64-darwin":  "terma_Darwin_x86_64.tar.gz",
	"aarch64-darwin": "terma_Darwin_arm64.tar.gz",
}

type source struct {
	URL  string `json:"url"`
	Hash string `json:"hash"`
}

type sources struct {
	Version   string            `json:"version"`
	Tag       string            `json:"tag"`
	Platforms map[string]source `json:"platforms"`
}

type options struct {
	tag             string
	checksums       string
	dist            string
	existing        string
	out             string
	baseURL         string
	skipOlder       bool
	allowPrerelease bool
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "nixsources:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	var o options
	fs := flag.NewFlagSet("nixsources", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.tag, "tag", "", "release tag, such as v0.4.0")
	fs.StringVar(&o.checksums, "checksums", "", "the release's checksums.txt")
	fs.StringVar(&o.dist, "dist", "", "folder holding the release archives, each checked against checksums.txt")
	fs.StringVar(&o.existing, "existing", "", "the sources.json to update")
	fs.StringVar(&o.out, "out", "", "where to write sources.json")
	fs.StringVar(&o.baseURL, "base-url", defaultBaseURL, "release download URL, without the tag")
	fs.BoolVar(&o.skipOlder, "skip-older", false, "leave sources.json alone when it already names a newer release")
	fs.BoolVar(&o.allowPrerelease, "allow-prerelease", false, "accept a prerelease or build tag")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if o.tag == "" || o.checksums == "" || o.out == "" {
		return errors.New("usage: nixsources -tag vX.Y.Z -checksums checksums.txt [-dist dir] [-existing sources.json] [-skip-older] [-base-url url] [-allow-prerelease] -out sources.json")
	}
	if !strings.HasPrefix(o.tag, "v") || !selfupdate.IsRelease(o.tag) {
		return fmt.Errorf("tag %q is not a release tag", o.tag)
	}
	if !o.allowPrerelease && strings.ContainsAny(o.tag, "-+") {
		return fmt.Errorf("tag %q is a prerelease: Nix users get full releases only", o.tag)
	}
	if o.existing != "" {
		current, err := readExisting(o.existing)
		if err != nil {
			return err
		}
		if current != "" && selfupdate.Newer(o.tag, current) {
			if !o.skipOlder {
				return fmt.Errorf("%s already names %s, newer than %s", o.existing, current, o.tag)
			}
			fmt.Fprintf(stdout, "%s already names %s, newer than %s: left unchanged\n", o.existing, current, o.tag)
			return nil
		}
	}
	sums, err := readChecksums(o.checksums)
	if err != nil {
		return err
	}
	s := sources{Version: strings.TrimPrefix(o.tag, "v"), Tag: o.tag, Platforms: map[string]source{}}
	base := strings.TrimSuffix(o.baseURL, "/")
	for system, name := range archives {
		sum, ok := sums[name]
		if !ok {
			return fmt.Errorf("%s does not list %s", o.checksums, name)
		}
		if o.dist != "" {
			if err := checkArchive(filepath.Join(o.dist, name), sum); err != nil {
				return err
			}
		}
		s.Platforms[system] = source{URL: base + "/" + o.tag + "/" + name, Hash: sri(sum)}
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(o.out), 0o755); err != nil {
		return err
	}
	tmp := o.out + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, o.out)
}

func readExisting(path string) (string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var s sources
	if err := json.Unmarshal(data, &s); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	version := s.Version
	if version == "" {
		version = s.Tag
	}
	if version == "" {
		return "", nil
	}
	version = "v" + strings.TrimPrefix(version, "v")
	if !selfupdate.IsRelease(version) {
		return "", fmt.Errorf("%s names %q, which is not a release", path, version)
	}
	return version, nil
}

func readChecksums(path string) (map[string][]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sums := map[string][]byte{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s: malformed line %q", path, line)
		}
		name := strings.TrimPrefix(fields[1], "*")
		if _, wanted := lookupSystem(name); !wanted {
			continue
		}
		sum, err := hex.DecodeString(fields[0])
		if err != nil || len(sum) != sha256.Size {
			return nil, fmt.Errorf("%s: %s has no SHA-256 digest", path, name)
		}
		if _, dup := sums[name]; dup {
			return nil, fmt.Errorf("%s lists %s twice", path, name)
		}
		sums[name] = sum
	}
	return sums, sc.Err()
}

func lookupSystem(name string) (string, bool) {
	for system, archive := range archives {
		if archive == name {
			return system, true
		}
	}
	return "", false
}

func checkArchive(path string, want []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), want) {
		return fmt.Errorf("%s does not match checksums.txt", path)
	}
	return nil
}

func sri(sum []byte) string {
	return "sha256-" + base64.StdEncoding.EncodeToString(sum)
}

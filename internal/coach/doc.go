package coach

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const sectionCore = "core"

//go:embed default.md
var embeddedGuide []byte

const (
	DirName     = "coach"
	liveFile    = "coach.md"
	overrideDir = "pack"
	DefaultID   = "default"
	maxDocSize  = 64 << 10
	coreLimit   = 4000
)

var (
	versionLine = regexp.MustCompile(`^<!-- terma-coach version: ([0-9]{1,9}) -->$`)
	sectionLine = regexp.MustCompile(`^<!-- section: (.*) -->$`)
	guideLine   = regexp.MustCompile(`^<!-- terma-coach guide: ([a-z0-9][a-z0-9._-]{0,63}) -->$`)
)

type Doc struct {
	ID      string
	Version int
	Source  string
	core    string
}

func (d Doc) Loaded() bool { return d.Version > 0 }

func (d Doc) Core() string { return d.core }

func Parse(data []byte) (Doc, error) {
	if len(data) == 0 || len(data) > maxDocSize {
		return Doc{}, errors.New("coach doc is empty or too large")
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	m := versionLine.FindStringSubmatch(strings.TrimSpace(lines[0]))
	if m == nil {
		return Doc{}, errors.New("coach doc has no version line")
	}
	v, err := strconv.Atoi(m[1])
	if err != nil || v < 1 {
		return Doc{}, errors.New("coach doc has a bad version")
	}
	d := Doc{ID: DefaultID, Version: v}
	inCore := false
	var buf []string
	for _, l := range lines[1:] {
		if p := guideLine.FindStringSubmatch(strings.TrimSpace(l)); p != nil && !inCore {
			d.ID = p[1]
			continue
		}
		if h := sectionLine.FindStringSubmatch(strings.TrimSpace(l)); h != nil {
			if h[1] != sectionCore || inCore {
				return Doc{}, errors.New("coach doc has a section other than one " + sectionCore + " section: " + h[1])
			}
			inCore = true
			continue
		}
		if inCore {
			buf = append(buf, l)
		}
	}
	d.core = strings.TrimSpace(strings.Join(buf, "\n"))
	if d.core == "" {
		return Doc{}, errors.New("coach doc is missing the " + sectionCore + " section")
	}
	if len(d.core) > coreLimit {
		return Doc{}, errors.New("coach doc's " + sectionCore + " section is over the size cap")
	}
	return d, nil
}

func overridePath(stateDir string) string {
	return filepath.Join(stateDir, DirName, overrideDir, liveFile)
}

func Load(stateDir, account string) Doc {
	if stateDir == "" {
		return Doc{}
	}
	if data, err := readBounded(overridePath(stateDir)); err == nil {
		if d, err := Parse(data); err == nil {
			d.Source = SourceOverride
			return d
		}
	}
	if _, d, ok := ReadEnvelope(stateDir, account); ok {
		return d
	}
	return embedded()
}

func embedded() Doc {
	d, err := Parse(embeddedGuide)
	if err != nil {
		return Doc{}
	}
	d.Source = SourceEmbedded
	return d
}

func UseGuide(stateDir, src string) (Doc, error) {
	if stateDir == "" {
		return Doc{}, errors.New("no state directory")
	}
	if info, err := os.Stat(src); err == nil && info.IsDir() {
		src = filepath.Join(src, liveFile)
	}
	data, err := readBounded(src)
	if err != nil {
		return Doc{}, err
	}
	d, err := Parse(data)
	if err != nil {
		return Doc{}, err
	}
	d.Source = SourceOverride
	path := overridePath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Doc{}, err
	}
	return d, config.WriteFileAtomic(path, data, 0o600)
}

func ResetGuide(stateDir string) error {
	if stateDir == "" {
		return nil
	}
	return os.RemoveAll(filepath.Dir(overridePath(stateDir)))
}

func readBounded(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxDocSize {
		return nil, errors.New("coach doc is not a small regular file")
	}
	return os.ReadFile(path)
}

package coach

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const (
	sectionCore      = "core"
	sectionHabits    = "habits"
	sectionFollowing = "following"
)

var sections = []string{sectionCore, sectionHabits, sectionFollowing}

//go:embed default.md
var embeddedGuide []byte

const (
	DirName     = "coach"
	liveFile    = "coach.md"
	overrideDir = "pack"
	DefaultID   = "default"
	maxDocSize  = 64 << 10
	textLimit   = 9000
)

var (
	versionLine = regexp.MustCompile(`^<!-- terma-coach version: ([0-9]{1,9}) -->$`)
	sectionLine = regexp.MustCompile(`^<!-- section: (.*) -->$`)
	guideLine   = regexp.MustCompile(`^<!-- terma-coach guide: ([a-z0-9][a-z0-9._-]{0,63}) -->$`)
)

type Doc struct {
	ID       string
	Version  int
	Source   string
	sections map[string]string
}

func (d Doc) Loaded() bool { return d.Version > 0 }

func (d Doc) text() string {
	return Join(d.sections[sectionCore], d.sections[sectionHabits], d.sections[sectionFollowing])
}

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
	d := Doc{ID: DefaultID, Version: v, sections: map[string]string{}}
	section := ""
	bodies := map[string][]string{}
	for _, l := range lines[1:] {
		if p := guideLine.FindStringSubmatch(strings.TrimSpace(l)); p != nil && section == "" {
			d.ID = p[1]
			continue
		}
		if h := sectionLine.FindStringSubmatch(strings.TrimSpace(l)); h != nil {
			section = h[1]
			if !slices.Contains(sections, section) {
				return Doc{}, errors.New("coach doc has an unknown section: " + section)
			}
			if _, seen := bodies[section]; seen {
				return Doc{}, errors.New("coach doc has more than one " + section + " section")
			}
			bodies[section] = []string{}
			continue
		}
		if section != "" {
			bodies[section] = append(bodies[section], l)
		}
	}
	for name, body := range bodies {
		d.sections[name] = strings.TrimSpace(strings.Join(body, "\n"))
	}
	if d.sections[sectionCore] == "" {
		return Doc{}, errors.New("coach doc is missing the " + sectionCore + " section")
	}
	if n := len(d.text()); n > textLimit {
		return Doc{}, fmt.Errorf("coach doc is %d bytes, over the %d-byte cap", n, textLimit)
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

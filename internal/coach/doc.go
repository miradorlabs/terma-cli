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

//go:embed coach.md
var embedded []byte

const (
	SectionCore         = "core"
	SectionToolFailures = "tool-failures"
	SectionLoops        = "loops"
	SectionPromptHabits = "prompt-habits"
	SectionCheckIns     = "check-ins"
)

var Sections = []string{SectionCore, SectionToolFailures, SectionLoops, SectionPromptHabits, SectionCheckIns}

const (
	DirName    = "coach"
	liveFile   = "coach.md"
	packDir    = "pack"
	DefaultID  = "default"
	maxDocSize = 64 << 10
	CoreLimit  = 4000
)

var (
	versionLine = regexp.MustCompile(`^<!-- terma-coach version: ([0-9]{1,9}) -->$`)
	sectionLine = regexp.MustCompile(`^<!-- section: ([a-z-]{1,32}) -->$`)
	packLine    = regexp.MustCompile(`^<!-- terma-coach pack: ([a-z0-9][a-z0-9._-]{0,63}) -->$`)
)

type Doc struct {
	follows  []HabitProfile
	budget   FollowConfig
	ID       string
	Version  int
	sections map[string]string
}

func (d Doc) Section(name string) string { return d.sections[name] }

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
	cur := ""
	var buf []string
	flush := func() {
		if cur != "" {
			d.sections[cur] = strings.TrimSpace(strings.Join(buf, "\n"))
		}
		buf = buf[:0]
	}
	for _, l := range lines[1:] {
		if p := packLine.FindStringSubmatch(strings.TrimSpace(l)); p != nil && cur == "" {
			d.ID = p[1]
			continue
		}
		if s := sectionLine.FindStringSubmatch(strings.TrimSpace(l)); s != nil {
			flush()
			cur = s[1]
			continue
		}
		buf = append(buf, l)
	}
	flush()
	for _, name := range Sections {
		if d.sections[name] == "" {
			return Doc{}, errors.New("coach doc is missing the " + name + " section")
		}
	}
	if len(d.sections[SectionCore]) > CoreLimit {
		return Doc{}, errors.New("coach doc's core section is over the size cap")
	}
	return d, nil
}

func Embedded() Doc {
	d, err := Parse(embedded)
	if err != nil {
		panic("embedded coach doc: " + err.Error())
	}
	return d
}

func LivePath(stateDir string) string { return filepath.Join(stateDir, DirName, liveFile) }

func PackPath(stateDir string) string { return filepath.Join(stateDir, DirName, packDir, liveFile) }

func Load(stateDir string) Doc {
	return loadBase(stateDir).withFollows(stateDir)
}

func loadBase(stateDir string) Doc {
	if stateDir != "" {
		for _, path := range []string{PackPath(stateDir), LivePath(stateDir)} {
			if data, err := readBounded(path); err == nil {
				if d, err := Parse(data); err == nil {
					return d
				}
			}
		}
	}
	return Embedded()
}

func UsePack(stateDir, src string) (Doc, error) {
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
	path := PackPath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Doc{}, err
	}
	return d, config.WriteFileAtomic(path, data, 0o600)
}

func ResetPack(stateDir string) error {
	if stateDir == "" {
		return nil
	}
	return os.RemoveAll(filepath.Dir(PackPath(stateDir)))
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

func WriteLive(stateDir string, data []byte) error {
	if stateDir == "" {
		return errors.New("no state directory")
	}
	if _, err := Parse(data); err != nil {
		return err
	}
	path := LivePath(stateDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomic(path, data, 0o600)
}

func Sync(stateDir string) (bool, error) {
	if data, err := readBounded(LivePath(stateDir)); err == nil {
		if live, err := Parse(data); err == nil && live.Version >= Embedded().Version {
			return false, nil
		}
	}
	return true, WriteLive(stateDir, embedded)
}

func Remove(stateDir string) error {
	if stateDir == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(stateDir, DirName))
}

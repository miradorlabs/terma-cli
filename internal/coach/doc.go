package coach

import (
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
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
	versionLine     = regexp.MustCompile(`^<!-- terma-coach version: ([0-9]{1,9}) -->$`)
	sectionLine     = regexp.MustCompile(`^<!-- section: (.*) -->$`)
	sectionName     = regexp.MustCompile(`^([a-z-]{1,32})(?:@([a-z0-9_-]{1,32}))?$`)
	packLine        = regexp.MustCompile(`^<!-- terma-coach pack: ([a-z0-9][a-z0-9._-]{0,63}) -->$`)
	variantSuffixes = map[string]string{
		notifications.NudgesGuide: "@" + notifications.NudgesGuide,
		notifications.NudgesQuiet: "@" + notifications.NudgesQuiet,
	}
)

type Doc struct {
	follows  []HabitProfile
	budget   FollowConfig
	followID string
	ID       string
	Version  int
	Source   string
	Rev      string
	sections map[string]string
}

func (d Doc) Section(name string) string { return d.sections[name] }

func (d Doc) sectionFor(name, level string) string {
	if suffix := variantSuffixes[level]; suffix != "" {
		if s := d.sections[name+suffix]; s != "" {
			return s
		}
	}
	return d.sections[name]
}

func isKnownSection(name string) bool {
	if slices.Contains(Sections, name) {
		return true
	}
	if suffix, ok := strings.CutPrefix(name, "nudge-"); ok {
		k := strings.ReplaceAll(suffix, "-", "_")
		if _, ok := kinds[k]; ok && nudgeSection(k) == name {
			return true
		}
	}
	return false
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
	d := Doc{ID: DefaultID, Version: v, Rev: bodySum(string(data))[:16], sections: map[string]string{}}
	cur := ""
	seenSection := false
	var buf []string
	flush := func() {
		if cur != "" {
			d.sections[cur] = strings.TrimSpace(strings.Join(buf, "\n"))
		}
		buf = buf[:0]
	}
	for _, l := range lines[1:] {
		if p := packLine.FindStringSubmatch(strings.TrimSpace(l)); p != nil && !seenSection {
			d.ID = p[1]
			continue
		}
		if h := sectionLine.FindStringSubmatch(strings.TrimSpace(l)); h != nil {
			flush()
			seenSection = true
			switch s := sectionName.FindStringSubmatch(h[1]); {
			case s == nil:
				cur = ""
			case s[2] == "":
				cur = s[1]
			case isKnownSection(s[1]) && variantSuffixes[s[2]] != "":
				cur = s[1] + "@" + s[2]
			default:
				cur = ""
			}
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
	for _, name := range []string{SectionCore, SectionCore + "@" + notifications.NudgesGuide, SectionCore + "@" + notifications.NudgesQuiet} {
		if len(d.sections[name]) > CoreLimit {
			return Doc{}, errors.New("coach doc's " + name + " section is over the size cap")
		}
	}
	return d, nil
}

var embeddedDoc = sync.OnceValue(func() Doc {
	d, err := Parse(embedded)
	if err != nil {
		panic("embedded coach doc: " + err.Error())
	}
	d.Source = SourceEmbedded
	return d
})

func Embedded() Doc { return embeddedDoc() }

func (d Doc) guideKey() string { return d.ID + "@" + strconv.Itoa(d.Version) + "#" + d.Rev }

func (d Doc) key() string { return d.guideKey() + d.followID }

func PackPath(stateDir string) string { return filepath.Join(stateDir, DirName, packDir, liveFile) }

func Load(stateDir, account string) Doc {
	return loadBase(stateDir, account).withFollows(stateDir)
}

func loadBase(stateDir, account string) Doc {
	if stateDir == "" {
		return Embedded()
	}
	if data, err := readBounded(PackPath(stateDir)); err == nil {
		if d, err := Parse(data); err == nil {
			d.Source = SourceOverride
			return d
		}
	}
	if _, d, ok := ReadEnvelope(stateDir, account); ok {
		return d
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
	d.Source = SourceOverride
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

func Remove(stateDir string) error {
	if stateDir == "" {
		return nil
	}
	return os.RemoveAll(filepath.Join(stateDir, DirName))
}

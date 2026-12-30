package relay

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/project"
)

const projectsDir, maxHeader = ".projects", 64 << 10

var errCorruptHeader = errors.New("corrupt project header")

type projectRoute struct{ account, enrollment, tool string }

func (rt projectRoute) toolLabel() string { return strings.TrimPrefix(rt.tool, noTool) }
func (rt projectRoute) String() string {
	return projectsDir + "/" + accountPrefix + rt.account + "/" + rt.enrollment + "/" + rt.tool
}
func validProjectRoute(rt projectRoute) bool {
	return rt.account != "" && validAccount(rt.account) && project.ValidID(rt.enrollment) && (rt.tool == noTool || project.ValidID(rt.tool))
}
func (o outbox) projectDir(rt projectRoute) string {
	return filepath.Join(o.dir, projectsDir, accountPrefix+rt.account, rt.enrollment, rt.tool)
}
func (o outbox) putProject(rt projectRoute, q Queued, e entry, body []byte) error {
	if o.dir == "" || !validProjectRoute(rt) {
		return fmt.Errorf("unusable route %q", rt)
	}
	header, err := json.Marshal(q)
	if err == nil {
		err = os.MkdirAll(o.projectDir(rt), 0o700)
	}
	if err != nil {
		return err
	}
	return config.WriteFileAtomicNoSync(filepath.Join(o.projectDir(rt), e.name), append(append(header, '\n'), body...), 0o600)
}
func readProjectHeader(path, account string) (Queued, error) {
	f, err := os.Open(path)
	if err != nil {
		return Queued{}, err
	}
	line, rerr := bufio.NewReader(io.LimitReader(f, maxHeader)).ReadBytes('\n')
	_ = f.Close()
	if rerr != nil && !errors.Is(rerr, io.EOF) {
		return Queued{}, rerr
	}
	var q Queued
	if rerr != nil || json.Unmarshal(line, &q) != nil {
		return Queued{}, errCorruptHeader
	}
	q.Account = cmp.Or(q.Account, account)
	return q, nil
}
func (o outbox) listProject(rt projectRoute) ([]entry, error) {
	des, err := readSubdirs(o.projectDir(rt))
	var out []entry
	for _, de := range des {
		if e, ok := parseEntry(de.Name()); ok && de.Type().IsRegular() {
			switch q, rerr := readProjectHeader(filepath.Join(o.projectDir(rt), e.name), rt.account); {
			case errors.Is(rerr, fs.ErrNotExist):
				continue
			case errors.Is(rerr, errCorruptHeader):
				e.corrupt = true
			case rerr != nil:
				e.unread, err = true, errors.Join(err, rerr)
			default:
				e.q = q
			}
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b entry) int { return strings.Compare(a.name, b.name) })
	return out, err
}

func readSubdirs(dir string) ([]os.DirEntry, error) {
	if des, err := os.ReadDir(dir); !errors.Is(err, fs.ErrNotExist) {
		return des, err
	}
	return nil, nil
}
func (o outbox) projectRoutes() ([]projectRoute, error) {
	root := filepath.Join(o.dir, projectsDir)
	accounts, err := readSubdirs(root)
	var out []projectRoute
	for _, a := range accounts {
		if account, ok := strings.CutPrefix(a.Name(), accountPrefix); ok && a.IsDir() && validAccount(account) && account != "" {
			enrollments, eerr := readSubdirs(filepath.Join(root, a.Name()))
			err = errors.Join(err, eerr)
			for _, en := range enrollments {
				if en.IsDir() {
					tools, terr := readSubdirs(filepath.Join(root, a.Name(), en.Name()))
					err = errors.Join(err, terr)
					for _, t := range tools {
						if rt := (projectRoute{account, en.Name(), t.Name()}); t.IsDir() && validProjectRoute(rt) {
							out = append(out, rt)
						}
					}
				}
			}
		}
	}
	return out, err
}
func pruneEmptyUp(dir string, levels int) {
	tmp, _ := filepath.Glob(filepath.Join(dir, config.TempPrefix+"*"))
	for _, p := range tmp {
		_ = os.Remove(p)
	}
	for range levels {
		_ = os.Remove(dir)
		dir = filepath.Dir(dir)
	}
}

func PurgeOldOutbox(dir string, now time.Time) (int, error) {
	o, dropped := outbox{dir: dir}, 0
	routes, err := o.routes()
	for _, rt := range routes {
		entries, _ := o.list(rt)
		d := o.routeDir(rt)
		for _, e := range entries {
			if config.Remove(filepath.Join(d, e.name)) == nil {
				dropped += e.records
			}
		}
		_ = os.Remove(filepath.Join(d, identity))
		levels := 3
		if rt.account != "" {
			levels = 4
		}
		pruneEmptyUp(d, levels)
	}
	if dropped > 0 {
		saved, _ := ReadOutboxLosses(dir)
		_ = writeLosses(dir, saved, lossesAt(map[string]int{lostNoDestination: dropped}, now))
	}
	return dropped, err
}

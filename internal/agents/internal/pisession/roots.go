package pisession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

const (
	envAgentDir   = "PI_CODING_AGENT_DIR"
	envConfigDir  = "PI_CONFIG_DIR"
	envSessionDir = "PI_CODING_AGENT_SESSION_DIR"
)

type Root struct {
	Dir    string
	Flat   bool
	Shared bool
}

func ExpandTilde(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	if p == "~" {
		return home
	}
	return filepath.Join(home, p[2:])
}

func OMPAgentDir() (string, error) {
	if dir := os.Getenv(envAgentDir); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	root := os.Getenv(envConfigDir)
	if root == "" {
		root = ".omp"
	}
	return filepath.Join(home, root, "agent"), nil
}

func OMPSessionRoots() ([]Root, error) {
	dir, err := OMPAgentDir()
	if err != nil {
		return nil, err
	}
	roots := []Root{{Dir: filepath.Join(dir, "sessions")}}
	if strings.TrimSpace(os.Getenv(envAgentDir)) == "" {
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			xdgSessions := filepath.Clean(filepath.Join(xdg, "omp", "sessions"))
			if !slices.ContainsFunc(roots, func(r Root) bool { return r.Dir == xdgSessions }) {
				roots = append(roots, Root{Dir: xdgSessions})
			}
		}
	}
	return roots, nil
}

func PiAgentDir() (string, error) {
	if d := os.Getenv(envAgentDir); d != "" {
		return filepath.Abs(ExpandTilde(d))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".pi", "agent"), nil
}

func PiSessionRoots() ([]Root, error) {
	agentDir, err := PiAgentDir()
	if err != nil {
		return nil, err
	}
	var roots []Root
	if env := os.Getenv(envSessionDir); env != "" {
		if abs, err := filepath.Abs(ExpandTilde(env)); err == nil {
			roots = append(roots, Root{Dir: abs, Flat: true, Shared: true})
		}
	} else if dir := settingsSessionDir(filepath.Join(agentDir, "settings.json")); dir != "" {
		roots = append(roots, Root{Dir: dir, Flat: true})
	}
	roots = append(roots, Root{Dir: filepath.Join(agentDir, "sessions")})
	return roots, nil
}

func settingsSessionDir(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var s struct {
		SessionDir string `json:"sessionDir"`
	}
	if json.Unmarshal(data, &s) != nil || strings.TrimSpace(s.SessionDir) == "" {
		return ""
	}
	dir := ExpandTilde(s.SessionDir)
	if !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Clean(dir)
}

func canon(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	if runtime.GOOS == "windows" {
		abs = strings.ToLower(abs)
	}
	return abs
}

func within(dir, root string) bool {
	if dir == root {
		return true
	}
	rel, err := filepath.Rel(root, dir)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func Overlaps(dir string, roots []Root) bool {
	d := canon(dir)
	for _, r := range roots {
		c := canon(r.Dir)
		if within(d, c) || within(c, d) {
			return true
		}
	}
	return false
}

func IsOMPProjectDir(dir string, ompRoots []Root) bool {
	parent := filepath.Dir(canon(dir))
	return slices.ContainsFunc(ompRoots, func(r Root) bool { return canon(r.Dir) == parent })
}

func HistoryNeedsCwd() bool {
	dir := os.Getenv(envAgentDir)
	session := ExpandTilde(os.Getenv(envSessionDir))
	xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
	return dir != "" && !filepath.IsAbs(dir) ||
		runtime.GOOS != "windows" && session != "" && !filepath.IsAbs(session) ||
		dir == "" && xdg != "" && !filepath.IsAbs(xdg)
}

package gitx

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func LocateFS(dir string) (root, gitDir string, ok bool) {
	if gd := os.Getenv("GIT_DIR"); gd != "" {
		wt := os.Getenv("GIT_WORK_TREE")
		if wt == "" {
			wt = dir
		}
		if gd, err := filepath.Abs(gd); err == nil {
			if wt, err := filepath.Abs(wt); err == nil && isDir(gd) {
				return filepath.Clean(wt), filepath.Clean(gd), true
			}
		}
		return "", "", false
	}
	cur, err := filepath.Abs(dir)
	if err != nil {
		return "", "", false
	}
	for {
		candidate := filepath.Join(cur, ".git")
		info, err := os.Lstat(candidate)
		if err == nil {
			switch {
			case info.IsDir():
				return cur, candidate, true
			case info.Mode().IsRegular():
				target := readGitdirFile(candidate)
				if target == "" {
					return "", "", false
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(cur, target)
				}
				if !isDir(target) {
					return "", "", false
				}
				return cur, filepath.Clean(target), true
			default:
				return "", "", false
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", false
		}
		cur = parent
	}
}

func readGitdirFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(data), "\n", 2)[0])
	if !strings.HasPrefix(line, "gitdir:") {
		return ""
	}
	return strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
}

func CommonDirFS(gitDir string) string {
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return gitDir
	}
	target := strings.TrimSpace(string(data))
	if target == "" {
		return gitDir
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(gitDir, target)
	}
	return filepath.Clean(target)
}

func LinkedWorktreeFS(gitDir string) (name, mainRoot string, ok bool) {
	if gitDir == "" {
		return "", "", false
	}
	gitDir = filepath.Clean(gitDir)
	common := CommonDirFS(gitDir)
	if common == gitDir {
		return "", "", false
	}
	if filepath.Base(common) == ".git" {
		mainRoot = filepath.Dir(common)
	}
	return filepath.Base(gitDir), mainRoot, true
}

func CommentCharFS(gitDir string) string {
	value := repositoryValueFS(gitDir, "core", "commentchar", "commentstring")
	if value == "" || value == AutoCommentChar {
		return "#"
	}
	return value
}

func CommitCleanupFS(gitDir string) string { return repositoryValueFS(gitDir, "commit", "cleanup") }

func CommitTemplateFS(gitDir string) string {
	path := repositoryValueFS(gitDir, "commit", "template")
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		return filepath.Join(home, rest)
	}
	return path
}

func repositoryValueFS(gitDir, section string, keys ...string) string {
	value := ""
	for _, path := range append(globalConfigPaths(), filepath.Join(CommonDirFS(gitDir), "config")) {
		for _, key := range keys {
			if v, ok := configValue(path, section, key); ok {
				value = v
			}
		}
	}
	return value
}

func OriginFS(gitDir string) (id, url string) {
	if gitDir == "" {
		return "", ""
	}
	raw, _ := configValue(filepath.Join(CommonDirFS(gitDir), "config"), `remote "origin"`, "url")
	return RepositoryID(raw), NormalizeRemote(raw)
}

func BranchFS(gitDir string) string {
	if gitDir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	ref, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "ref: ")
	if !ok {
		return ""
	}
	branch, _ := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/")
	if branch == strings.TrimSpace(ref) {
		return ""
	}
	if strings.HasPrefix(branch, ".") || strings.Contains(branch, "/.") {
		return ""
	}
	return branch
}

func GlobalHooksPathFS() string {
	value := ""
	for _, path := range globalConfigPaths() {
		if v, ok := configValue(path, "core", "hookspath"); ok {
			value = v
		}
	}
	return value
}

func HooksPathFS(gitDir string) (local, worktree string) {
	common := CommonDirFS(gitDir)
	local, _ = configValue(filepath.Join(common, "config"), "core", "hookspath")
	if v, _ := configValue(filepath.Join(common, "config"), "extensions", "worktreeconfig"); strings.EqualFold(v, "true") {
		worktree, _ = configValue(filepath.Join(gitDir, "config.worktree"), "core", "hookspath")
	}
	return local, worktree
}

func RepositoryFS(gitDir string) string {
	id, _ := OriginFS(gitDir)
	return id
}

func globalConfigPaths() []string {
	if p := os.Getenv("GIT_CONFIG_GLOBAL"); p != "" {
		return []string{p}
	}
	home := os.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	var paths []string
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" && home != "" {
		xdg = filepath.Join(home, ".config")
	}
	if xdg != "" {
		paths = append(paths, filepath.Join(xdg, "git", "config"))
	}
	if home != "" {
		paths = append(paths, filepath.Join(home, ".gitconfig"))
	}
	return paths
}

func configValue(path, section, key string) (string, bool) {
	values := configValues(path, section, key)
	if len(values) == 0 {
		return "", false
	}
	return values[len(values)-1], true
}

func configValues(path, section, key string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var (
		inSection bool
		values    []string
	)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "["), "]"))
			inSection = strings.EqualFold(name, section)
			continue
		}
		if !inSection {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), key) {
			continue
		}
		values = append(values, unquoteConfigValue(v))
	}
	return values
}

type FileStat struct {
	Path    string
	OldPath string
	Added   int
	Deleted int
	Binary  bool
}

type Commit struct {
	SHA         string
	AuthorEmail string
	Message     string
	Files       []FileStat
	Branch      string
	Parents     []string
}

func (c Commit) IsMerge() bool { return len(c.Parents) > 1 }

const squashSubject = "Squashed commit of the following:"

func (c Commit) IsSquash() bool {
	subject, _, _ := strings.Cut(c.Message, "\n")
	return strings.HasPrefix(strings.TrimSpace(subject), squashSubject)
}

func (c Commit) Paths() []string {
	if len(c.Files) == 0 {
		return nil
	}
	paths := make([]string, 0, len(c.Files))
	for _, f := range c.Files {
		paths = append(paths, f.Path)
	}
	return paths
}

func LastCommit(ctx context.Context, dir string) (Commit, error) {
	out, err := run(ctx, dir, "log", "-1", "-z", "--format=%H%x1f%ae%x1f%D%x1f%P%x1f%B%x1e", "--numstat", "-M", "HEAD")
	if err != nil {
		return Commit{}, err
	}
	head, tail, _ := strings.Cut(out, "\x1e")
	parts := strings.SplitN(head, "\x1f", 5)
	if len(parts) < 5 {
		return Commit{}, errNoCommit
	}
	return Commit{
		SHA:         parts[0],
		AuthorEmail: parts[1],
		Branch:      branchFromRefs(parts[2]),
		Parents:     strings.Fields(parts[3]),
		Message:     strings.TrimRight(parts[4], "\n"),
		Files:       parseNumstat(tail),
	}, nil
}

func parseNumstat(block string) []FileStat {
	block = strings.TrimPrefix(block, "\x00")
	block = strings.TrimPrefix(block, "\n")
	records := strings.Split(block, "\x00")
	var out []FileStat
	for i := 0; i < len(records); i++ {
		rec := records[i]
		if rec == "" {
			continue
		}
		addedField, rest, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		deletedField, path, ok := strings.Cut(rest, "\t")
		if !ok {
			continue
		}
		oldPath := ""
		if path == "" {
			if i+2 >= len(records) {
				break
			}
			oldPath, path = records[i+1], records[i+2]
			i += 2
		}
		if path == "" {
			continue
		}
		added, addedOK := parseCount(addedField)
		deleted, deletedOK := parseCount(deletedField)
		out = append(out, FileStat{
			Path:    path,
			OldPath: oldPath,
			Added:   added,
			Deleted: deleted,
			Binary:  !addedOK || !deletedOK,
		})
	}
	return out
}

func parseCount(field string) (int, bool) {
	n, err := strconv.Atoi(field)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func branchFromRefs(refs string) string {
	for ref := range strings.SplitSeq(refs, ",") {
		ref = strings.TrimSpace(ref)
		if name, ok := strings.CutPrefix(ref, "HEAD -> "); ok {
			return strings.TrimSpace(name)
		}
	}
	return ""
}

func unquoteConfigValue(v string) string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "\"") {
		rest := v[1:]
		var b strings.Builder
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case '\\':
				if i+1 < len(rest) {
					i++
					b.WriteByte(rest[i])
				}
			case '"':
				return b.String()
			default:
				b.WriteByte(rest[i])
			}
		}
		return b.String()
	}
	if i := strings.IndexAny(v, "#;"); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

package gitx

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const Timeout = 2 * time.Second

var ErrNotRepo = errors.New("not a git repository")

var errNoCommit = errors.New("no commit at HEAD")

const AutoCommentChar = "auto"

func MessageSettings(ctx context.Context, dir string) (commentChar, cleanup, template string) {
	out, _ := run(ctx, dir, "config", "--get-regexp", `^(core\.comment(char|string)|commit\.(cleanup|template))$`)
	for line := range strings.SplitSeq(out, "\n") {
		switch key, value, _ := strings.Cut(line, " "); key {
		case "commit.cleanup":
			cleanup = value
		case "commit.template":
			template = value
		default:
			commentChar = value
		}
	}
	if rest, ok := strings.CutPrefix(template, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			template = filepath.Join(home, rest)
		}
	}
	return cmp.Or(commentChar, "#"), cleanup, template
}

func run(ctx context.Context, dir string, args ...string) (string, error) {
	return runWithin(ctx, Timeout, dir, args...)
}

func runWithin(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("git %s: did not finish within %s", subcommand(args), timeout)
		}
		msg := strings.TrimSpace(stderr.String())
		if strings.Contains(msg, "not a git repository") {
			return "", ErrNotRepo
		}
		if msg == "" {
			return "", fmt.Errorf("git %s: %w", subcommand(args), err)
		}
		return "", fmt.Errorf("git %s: %s", subcommand(args), msg)
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
}

func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-c" || a == "-C":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a
		}
	}
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

func Locate(ctx context.Context, dir string) (root, gitDir string, err error) {
	out, err := run(ctx, dir, "rev-parse", "--show-toplevel", "--absolute-git-dir")
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 2 {
		return "", "", fmt.Errorf("git rev-parse: unexpected output %q", out)
	}
	return filepath.Clean(lines[0]), filepath.Clean(lines[1]), nil
}

type StagedFile struct {
	Path    string
	OldPath string
}

func StagedFiles(ctx context.Context, dir string) ([]StagedFile, error) {
	out, err := run(ctx, dir, "diff", "--cached", "--name-status", "-M", "--diff-filter=ACMR", "-z")
	if err != nil {
		return nil, err
	}
	records := strings.Split(out, "\x00")
	var files []StagedFile
	for i := 0; i < len(records); i++ {
		status := records[i]
		if status == "" || i+1 >= len(records) {
			continue
		}
		f := StagedFile{Path: records[i+1]}
		i++
		if status[0] == 'R' {
			if i+1 >= len(records) {
				break
			}
			f.OldPath, f.Path = f.Path, records[i+1]
			i++
		}
		if f.Path != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

func ConfigGet(ctx context.Context, dir, key string) string {
	out, _ := run(ctx, dir, "config", "--get", key)
	return out
}

func ConfigSet(ctx context.Context, dir, key, value string) error {
	_, err := run(ctx, dir, "config", "--local", key, value)
	return err
}

func ConfigUnset(ctx context.Context, dir, key string) error {
	_, err := run(ctx, dir, "config", "--local", "--unset", key)
	if err != nil && strings.Contains(err.Error(), "exit status 5") {
		return nil
	}
	if err != nil && ConfigGet(ctx, dir, key) == "" {
		return nil
	}
	return err
}

func Relativize(root, path string) string {
	if !filepath.IsAbs(path) {
		return filepath.ToSlash(filepath.Clean(path))
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.ToSlash(rel)
}

func NormalizeRemote(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		at := strings.LastIndex(raw, "@")
		colon := strings.Index(raw[at+1:], ":")
		if at >= 0 && colon >= 0 && !strings.ContainsAny(raw[:at+1+colon], `/\`) {
			host := raw[at+1 : at+1+colon]
			path := raw[at+1+colon+1:]
			return "https://" + host + "/" + strings.TrimSuffix(strings.TrimPrefix(path, "/"), ".git")
		}
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	u.User = nil
	switch u.Scheme {
	case "http", "https", "ssh", "git":
		u.Scheme = "https"
	default:
		return ""
	}
	u.Path = strings.TrimSuffix(u.Path, ".git")
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}

func RepositoryID(raw string) string {
	u, err := url.Parse(NormalizeRemote(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	path := strings.Trim(strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), "/")
	if path == "" {
		return ""
	}
	return strings.ToLower(u.Hostname()) + "/" + path
}

func Git(ctx context.Context, dir string, args ...string) (string, error) {
	return runWithin(ctx, setupTimeout, dir, args...)
}

const setupTimeout = time.Minute

type Origin struct {
	Provider, Owner, Name string
}

var providers = map[string]string{
	"github.com":    semconv.VCSProviderNameGithub,
	"gitlab.com":    semconv.VCSProviderNameGitlab,
	"bitbucket.org": semconv.VCSProviderNameBitbucket,
	"gitea.com":     semconv.VCSProviderNameGitea,
}

func ParseOrigin(id string) (Origin, bool) {
	host, path, _ := strings.Cut(id, "/")
	i := strings.LastIndexByte(path, '/')
	if i <= 0 || i == len(path)-1 {
		return Origin{}, false
	}
	return Origin{Provider: providers[host], Owner: path[:i], Name: path[i+1:]}, true
}

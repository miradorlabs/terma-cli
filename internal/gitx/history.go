package gitx

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const HistoryCommitTimeout = 500 * time.Millisecond

type boundedOutput struct{ buf bytes.Buffer }

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > 1<<20 {
		return 0, io.ErrShortWrite
	}
	return b.buf.Write(p)
}

func readCommitGit(ctx context.Context, root, input string, args ...string) (string, bool) {
	opts := []string{"--no-pager", "--no-replace-objects", "-C", root,
		"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "log.showSignature=false"}
	cmd := exec.CommandContext(ctx, "git", append(opts, args...)...)
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = append(detachedEnv(), "GIT_ALLOW_PROTOCOL=", "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = 100 * time.Millisecond
	var out boundedOutput
	cmd.Stdout = &out
	if cmd.Run() != nil || ctx.Err() != nil || !utf8.Valid(out.buf.Bytes()) {
		return "", false
	}
	return out.buf.String(), true
}

func HistoryCommit(ctx context.Context, root, gitDir, short string) (Commit, bool) {
	if len(short) < 7 || len(short) > 64 || strings.Trim(short, "0123456789abcdef") != "" {
		return Commit{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, HistoryCommitTimeout)
	defer cancel()
	if _, err := os.Lstat(filepath.Join(CommonDirFS(gitDir), "objects", "info", "alternates")); !os.IsNotExist(err) {
		return Commit{}, false
	}
	result, ok := readCommitGit(ctx, root, "", "rev-parse", "--absolute-git-dir", "--disambiguate="+short)
	dir, ids, found := strings.Cut(result, "\n")
	if !ok || !found || filepath.Clean(dir) != gitDir {
		return Commit{}, false
	}
	sha := strings.TrimSuffix(ids, "\n")
	if strings.Contains(sha, "\n") {
		types, ok := readCommitGit(ctx, root, ids, "cat-file", "--batch-check=%(objectname) %(objecttype)")
		if !ok || strings.Contains(types, " missing\n") {
			return Commit{}, false
		}
		sha = ""
		for line := range strings.Lines(types) {
			if id, commit := strings.CutSuffix(line, " commit\n"); commit {
				if sha != "" {
					return Commit{}, false
				}
				sha = id
			}
		}
	}
	if !ValidOID(sha) || !strings.HasPrefix(sha, short) {
		return Commit{}, false
	}
	out, ok := readCommitGit(ctx, root, "", "log", "-1", "--no-walk", "--no-ext-diff", "--no-textconv", "--no-notes", "--no-color", "-z", "--format=%H%x00%s%x00%P%x00", "--numstat", "-M", sha, "--")
	parts := strings.SplitN(out, "\x00", 4)
	if !ok || len(parts) != 4 || parts[0] != sha || !strings.HasSuffix(out, "\x00") {
		return Commit{}, false
	}
	c := Commit{SHA: sha, Message: parts[1], Parents: strings.Fields(parts[2]), Files: parseNumstat(parts[3])}
	return c, !c.IsMerge() && len(c.Files) > 0
}

func HistoryTouchedSince(ctx context.Context, root, sha string, since time.Time, paths []string) (bool, bool) {
	ctx, cancel := context.WithTimeout(ctx, HistoryCommitTimeout)
	defer cancel()
	args := append([]string{"--literal-pathspecs", "log", "-1", "--full-history", "--no-ext-diff", "--format=%H", "--since=@" + strconv.FormatInt(since.Unix(), 10), sha + "^", "--"}, paths...)
	out, ok := readCommitGit(ctx, root, "", args...)
	return out != "", ok
}

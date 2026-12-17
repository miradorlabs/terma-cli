package gitx

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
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

func readCommitGit(ctx context.Context, root, gitDir string, args ...string) (string, bool) {
	opts := []string{"--no-pager", "--no-replace-objects", "--git-dir=" + gitDir, "--work-tree=" + root,
		"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "log.showSignature=false"}
	cmd := exec.CommandContext(ctx, "git", append(opts, args...)...)
	cmd.Dir = root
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
	ids, ok := readCommitGit(ctx, root, gitDir, "rev-parse", "--disambiguate="+short)
	sha := strings.TrimSuffix(ids, "\n")
	if !ok || !ValidOID(sha) || !strings.HasPrefix(sha, short) {
		return Commit{}, false
	}
	out, ok := readCommitGit(ctx, root, gitDir, "log", "-1", "--no-walk", "--no-ext-diff", "--no-textconv", "--no-notes", "--no-color", "-z", "--format=%H%x00%s%x00%P%x00", "--numstat", "-M", sha, "--")
	parts := strings.SplitN(out, "\x00", 4)
	if !ok || len(parts) != 4 || parts[0] != sha || !strings.HasSuffix(out, "\x00") {
		return Commit{}, false
	}
	c := Commit{SHA: sha, Message: parts[1], Parents: strings.Fields(parts[2]), Files: parseNumstat(parts[3])}
	return c, !c.IsMerge() && len(c.Files) > 0
}

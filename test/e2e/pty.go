package e2e

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/hinshun/vt10x"
)

type Terminal struct {
	cmd            *exec.Cmd
	f              *os.File
	mu             sync.Mutex
	raw            strings.Builder
	done           chan error
	consumed       int
	screen         vt10x.Terminal
	consumedScreen string
}

func Start(dir string, env []string, rows, cols uint16, name string, args ...string) (*Terminal, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: cols})
	if err != nil {
		return nil, err
	}
	t := &Terminal{cmd: cmd, f: f, done: make(chan error, 1), screen: vt10x.New(vt10x.WithSize(int(cols), int(rows)))}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := f.Read(buf)
			if n > 0 {
				t.mu.Lock()
				t.raw.Write(buf[:n])
				_, _ = t.screen.Write(buf[:n])
				t.mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { t.done <- cmd.Wait() }()
	return t, nil
}

var (
	cursorRightRE = regexp.MustCompile(`\x1b\[(\d*)C`)
	ansiRE        = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[a-zA-Z]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][A-Za-z0-9]|\x1b[=>78]|\r`)
)

func (t *Terminal) Text() string {
	t.mu.Lock()
	raw := t.raw.String()
	if t.screen != nil {
		lines := strings.Split(t.screen.String(), "\n")
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], " ")
		}
		raw += "\n" + strings.TrimRight(strings.Join(lines, "\n"), "\n")
	}
	t.mu.Unlock()
	return Strip(raw)
}

func Strip(s string) string {
	s = cursorRightRE.ReplaceAllStringFunc(s, func(m string) string {
		n := 1
		if d := cursorRightRE.FindStringSubmatch(m)[1]; d != "" {
			fmt.Sscanf(d, "%d", &n)
		}
		if n > 200 {
			n = 200
		}
		return strings.Repeat(" ", n)
	})
	return ansiRE.ReplaceAllString(s, "")
}

func (t *Terminal) TextSince() string {
	t.mu.Lock()
	raw := t.raw.String()[t.consumed:]
	t.mu.Unlock()
	return Strip(raw)
}

func (t *Terminal) Consume() {
	t.mu.Lock()
	t.consumed = t.raw.Len()
	if t.screen != nil {
		t.consumedScreen = t.screen.String()
	}
	t.mu.Unlock()
}

func (t *Terminal) Screen() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.screen == nil {
		return ""
	}
	lines := strings.Split(t.screen.String(), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	return strings.Join(lines, "\n")
}

func (t *Terminal) Raw() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.raw.String()
}

func (t *Terminal) Expect(re *regexp.Regexp, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		if m := t.matchSince(re); m != "" {
			return m, nil
		}
		select {
		case err := <-t.done:
			t.done <- err
			if m := t.matchSince(re); m != "" {
				return m, nil
			}
			return "", fmt.Errorf("program exited before %q appeared (%v)", re, err)
		default:
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("timed out waiting for %q", re)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (t *Terminal) matchSince(re *regexp.Regexp) string {
	if m := re.FindString(t.TextSince()); m != "" {
		return m
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.screen == nil {
		return ""
	}
	before := re.FindAllString(t.consumedScreen, -1)
	after := re.FindAllString(t.screen.String(), -1)
	if len(after) > len(before) {
		return after[len(after)-1]
	}
	return ""
}

func (t *Terminal) ExpectAny(timeout time.Duration, res ...*regexp.Regexp) (int, error) {
	deadline := time.Now().Add(timeout)
	for {
		for i, re := range res {
			if t.matchSince(re) != "" {
				return i, nil
			}
		}
		select {
		case err := <-t.done:
			t.done <- err
			return -1, fmt.Errorf("program exited before a prompt appeared (%v)", err)
		default:
		}
		if time.Now().After(deadline) {
			return -1, fmt.Errorf("timed out waiting for any of %d patterns", len(res))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (t *Terminal) Send(s string) error {
	_, err := io.WriteString(t.f, s)
	return err
}

func (t *Terminal) Type(s string) error {
	for _, r := range s {
		if err := t.Send(string(r)); err != nil {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	return t.Send("\r")
}

func (t *Terminal) Close(exitCommand string, grace time.Duration) error {
	if exitCommand != "" {
		_ = t.Type(exitCommand)
	}
	select {
	case err := <-t.done:
		t.done <- err
		_ = t.f.Close()
		return err
	case <-time.After(grace):
		_ = t.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-t.done:
			t.done <- err
			_ = t.f.Close()
			return err
		case <-time.After(5 * time.Second):
			_ = t.cmd.Process.Kill()
			_ = t.f.Close()
			return fmt.Errorf("killed after %v", grace)
		}
	}
}

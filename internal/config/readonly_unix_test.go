//go:build unix

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func unprivileged(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
}

func lockDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

func TestReadOnlyErrorsTreatsReadOnlyErrorAsTerminal(t *testing.T) {
	t.Parallel()
	bare := &ReadOnlyError{Path: "/a", Err: fs.ErrPermission}
	ros, ok := ReadOnlyErrors(bare)
	if !ok || len(ros) != 1 || ros[0] != bare {
		t.Fatalf("bare: got %v %v", ros, ok)
	}
	wrapped := fmt.Errorf("agent: %w", errors.Join(bare, &ReadOnlyError{Path: "/b", Err: syscall.EROFS}))
	ros, ok = ReadOnlyErrors(wrapped)
	if !ok || len(ros) != 2 || ros[1].Path != "/b" {
		t.Fatalf("joined: got %v %v", ros, ok)
	}
}

func TestReadOnlyErrorsRejectsMixedErrors(t *testing.T) {
	t.Parallel()
	ro := &ReadOnlyError{Path: "/a", Err: fs.ErrPermission}
	for name, err := range map[string]error{
		"nil":              nil,
		"hard":             errors.New("disk full"),
		"raw permission":   fs.ErrPermission,
		"joined hard":      errors.Join(ro, errors.New("corrupt")),
		"rollback":         fmt.Errorf("write: %w; restore: %w", ro, errors.New("journal gone")),
		"state write":      fmt.Errorf("%w: %w", ErrStateWrite, ro),
		"bare sentinel":    ErrReadOnly,
		"wrapped sentinel": fmt.Errorf("x: %w", ErrReadOnly),
	} {
		if ros, ok := ReadOnlyErrors(err); ok || ros != nil {
			t.Errorf("%s: got %v %v, want nil false", name, ros, ok)
		}
	}
	if IsReadOnly(syscall.EACCES) || IsReadOnly(fs.ErrPermission) {
		t.Fatal("raw OS permission errors must not count as read-only config")
	}
}

func TestWrapReadOnly(t *testing.T) {
	t.Parallel()
	if WrapReadOnly("/a", nil) != nil {
		t.Fatal("nil must stay nil")
	}
	hard := errors.New("disk full")
	if !errors.Is(WrapReadOnly("/a", hard), hard) || IsReadOnly(WrapReadOnly("/a", hard)) {
		t.Fatal("hard errors must pass through unchanged")
	}
	err := WrapReadOnly("/logical", &os.PathError{Op: "open", Path: "/real", Err: syscall.EROFS})
	var ro *ReadOnlyError
	if !errors.As(err, &ro) || ro.Path != "/logical" || !IsReadOnly(err) {
		t.Fatalf("EROFS: got %v", err)
	}
	again := WrapReadOnly("", err)
	if !errors.As(again, &ro) || ro.Path != "/logical" {
		t.Fatalf("rewrap kept path: got %v", again)
	}
}

func TestWriteExternalFileRefusesFileWithoutWriteBits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	if err := os.WriteFile(path, []byte("old\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	err := WriteExternalFile(path, path, []byte("new\n"), 0o644)
	if !IsReadOnly(err) {
		t.Fatalf("got %v, want read-only", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "old\n" {
		t.Fatalf("file changed to %q", data)
	}
}

func TestWriteExternalFileWritesRootOwnedStyleWritableFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteExternalFile(path, path, []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "new\n" {
		t.Fatalf("got %q", data)
	}
}

func TestWriteExternalFileModeTolerance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		have, want os.FileMode
		ok         bool
	}{
		{0o444, 0o644, true},
		{0o400, 0o600, true},
		{0o444, 0o600, false},
		{0o400, 0o700, false},
		{0o555, 0o644, false},
	} {
		path := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(path, []byte("same\n"), tc.have); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, tc.have); err != nil {
			t.Fatal(err)
		}
		err := WriteExternalFile(path, path, []byte("same\n"), tc.want)
		if tc.ok && err != nil {
			t.Errorf("%o for %o: got %v, want nil", tc.have, tc.want, err)
		}
		if !tc.ok && !IsReadOnly(err) {
			t.Errorf("%o for %o: got %v, want read-only", tc.have, tc.want, err)
		}
	}
}

func TestWriteExternalFileThroughReadOnlyDirSymlink(t *testing.T) {
	t.Parallel()
	unprivileged(t)
	store := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(store, "hooks.json")
	if err := os.WriteFile(target, []byte("old\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	lockDir(t, store)
	home := t.TempDir()
	link := filepath.Join(home, "hooks.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	writePath, linked, err := ResolveWritePath(link)
	if err != nil || !linked {
		t.Fatalf("resolve: %v %v", linked, err)
	}
	if err := WriteExternalFile(link, writePath, []byte("old\n"), 0o644); err != nil {
		t.Fatalf("matching content: %v", err)
	}
	err = WriteExternalFile(link, writePath, []byte("new\n"), 0o644)
	var ro *ReadOnlyError
	if !errors.As(err, &ro) || ro.Path != link {
		t.Fatalf("got %v, want read-only naming the link", err)
	}
	missing := filepath.Join(store, "sub", "x.json")
	if err := WriteExternalFile(missing, missing, []byte("x"), 0o644); !IsReadOnly(err) {
		t.Fatalf("missing dir under read-only parent: got %v", err)
	}
}

func TestWriteExternalFileReadOnlyDirMatchingWritableModeFile(t *testing.T) {
	t.Parallel()
	unprivileged(t)
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	lockDir(t, dir)
	if err := WriteExternalFile(path, path, []byte("x"), 0o644); err != nil {
		t.Fatalf("subset mode in read-only dir: %v", err)
	}
}

func TestRemoveExternalFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := RemoveExternalFile(filepath.Join(dir, "missing")); err != nil {
		t.Fatalf("missing: %v", err)
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RemoveExternalFile(plain); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(plain); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("plain file survived")
	}
	locked := filepath.Join(dir, "locked")
	if err := os.WriteFile(locked, nil, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := RemoveExternalFile(locked); !IsReadOnly(err) {
		t.Fatalf("0444: got %v", err)
	}
	if _, err := os.Lstat(locked); err != nil {
		t.Fatal("0444 file removed")
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := RemoveExternalFile(dangling); !IsReadOnly(err) {
		t.Fatalf("dangling: got %v", err)
	}
	if _, err := os.Lstat(dangling); err != nil {
		t.Fatal("dangling managed symlink removed")
	}
	roTarget := filepath.Join(dir, "ro-target")
	if err := os.WriteFile(roTarget, nil, 0o444); err != nil {
		t.Fatal(err)
	}
	roLink := filepath.Join(dir, "ro-link")
	if err := os.Symlink(roTarget, roLink); err != nil {
		t.Fatal(err)
	}
	if err := RemoveExternalFile(roLink); !IsReadOnly(err) {
		t.Fatalf("link to 0444: got %v", err)
	}
	if _, err := os.Lstat(roLink); err != nil {
		t.Fatal("managed symlink removed")
	}
	rwTarget := filepath.Join(dir, "rw-target")
	if err := os.WriteFile(rwTarget, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	rwLink := filepath.Join(dir, "rw-link")
	if err := os.Symlink(rwTarget, rwLink); err != nil {
		t.Fatal(err)
	}
	if err := RemoveExternalFile(rwLink); err != nil {
		t.Fatalf("writable link: %v", err)
	}
	if _, err := os.Stat(rwTarget); err != nil {
		t.Fatal("removing a link removed its target")
	}
}

func TestRemoveExternalFileInReadOnlyDir(t *testing.T) {
	t.Parallel()
	unprivileged(t)
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	lockDir(t, dir)
	var ro *ReadOnlyError
	if err := RemoveExternalFile(path); !errors.As(err, &ro) || ro.Path != path {
		t.Fatalf("got %v", err)
	}
}

func TestWriteFileAtomicStaysStrict(t *testing.T) {
	t.Parallel()
	unprivileged(t)
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lockDir(t, dir)
	err := WriteFileAtomic(filepath.Join(dir, "x.json"), []byte("x"), 0o600)
	if err == nil || IsReadOnly(err) {
		t.Fatalf("got %v, want a hard error", err)
	}
	if err := WriteJSON(filepath.Join(dir, "y.json"), map[string]int{}, 0o600); err == nil || IsReadOnly(err) {
		t.Fatalf("WriteJSON: got %v, want a hard error", err)
	}
}

func TestPathReadOnlyUnix(t *testing.T) {
	unprivileged(t)
	t.Parallel()
	lockedDir := t.TempDir()
	inLocked := filepath.Join(lockedDir, "settings.json")
	lockedTarget := filepath.Join(lockedDir, "store.json")
	for _, p := range []string{inLocked, lockedTarget} {
		if err := os.WriteFile(p, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(lockedTarget, 0o444); err != nil {
		t.Fatal(err)
	}
	lockDir(t, lockedDir)

	open := t.TempDir()
	writableTarget := filepath.Join(open, "target.json")
	if err := os.WriteFile(writableTarget, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	link := func(name, target string) string {
		t.Helper()
		p := filepath.Join(open, name)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	toLocked := link("to-locked.json", lockedTarget)
	toWritable := link("to-writable.json", writableTarget)
	dangling := link("dangling.json", filepath.Join(open, "gone.json"))
	lockedLink := link("locked-dir", lockedDir)

	for _, tc := range []struct {
		name string
		path string
		want bool
	}{
		{"writable file in a read-only directory", inLocked, true},
		{"symlink to a read-only file in a read-only directory", toLocked, true},
		{"symlink to a writable file", toWritable, false},
		{"dangling symlink", dangling, false},
		{"missing file below a read-only directory", filepath.Join(lockedDir, "sub", "new.json"), true},
		{"missing file in a symlinked read-only directory", filepath.Join(lockedLink, "new.json"), true},
	} {
		if got := PathReadOnly(tc.path); got != tc.want {
			t.Errorf("%s: PathReadOnly(%q) = %v, want %v", tc.name, tc.path, got, tc.want)
		}
	}
	if _, err := os.Lstat(filepath.Join(open, "gone.json")); err == nil {
		t.Fatal("PathReadOnly created a dangling symlink's target")
	}
}

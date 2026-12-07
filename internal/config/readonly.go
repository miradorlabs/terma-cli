package config

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

var ErrReadOnly = errors.New("read-only configuration")

var ErrStateWrite = errors.New("terma state write failed")

type ReadOnlyError struct {
	Path string
	Err  error
}

func (e *ReadOnlyError) Error() string { return fmt.Sprintf("%s is read-only (%v)", e.Path, e.Err) }

func (e *ReadOnlyError) Unwrap() []error { return []error{ErrReadOnly, e.Err} }

func IsReadOnly(err error) bool { return errors.Is(err, ErrReadOnly) }

func WrapReadOnly(logicalPath string, err error) error {
	if err == nil {
		return nil
	}
	if ro, ok := err.(*ReadOnlyError); ok {
		return &ReadOnlyError{Path: cmp.Or(logicalPath, ro.Path), Err: ro.Err}
	}
	if isReadOnlyOS(err) {
		return &ReadOnlyError{Path: logicalPath, Err: err}
	}
	return err
}

func ReadOnlyErrors(err error) ([]*ReadOnlyError, bool) {
	if err == nil || !IsReadOnly(err) {
		return nil, false
	}
	var ros []*ReadOnlyError
	if !collectReadOnly(err, &ros) || len(ros) == 0 {
		return nil, false
	}
	return ros, true
}

func collectReadOnly(err error, ros *[]*ReadOnlyError) bool {
	if ro, ok := err.(*ReadOnlyError); ok {
		*ros = append(*ros, ro)
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		walked := false
		for _, child := range joined.Unwrap() {
			if child == nil {
				continue
			}
			if !collectReadOnly(child, ros) {
				return false
			}
			walked = true
		}
		return walked
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		inner := wrapped.Unwrap()
		return inner != nil && collectReadOnly(inner, ros)
	}
	return false
}

func WriteExternalFile(logicalPath, writePath string, data []byte, perm os.FileMode) error {
	if mode, ok := holds(writePath, data); ok {
		if sameMode(mode, perm) {
			return nil
		}
		if mode&^perm == 0 && mode&0o111 == perm&0o111 && (mode&0o222 == 0 || isReadOnlyDir(filepath.Dir(writePath))) {
			return nil
		}
	}
	if info, err := os.Stat(writePath); err == nil && hasNoWriteBits(info) {
		return &ReadOnlyError{Path: logicalPath, Err: fs.ErrPermission}
	}
	dirPerm := os.FileMode(0o700)
	if perm&0o077 != 0 {
		dirPerm = 0o755
	}
	if err := os.MkdirAll(filepath.Dir(writePath), dirPerm); err != nil {
		return WrapReadOnly(logicalPath, err)
	}
	return WrapReadOnly(logicalPath, WriteFileAtomic(writePath, data, perm))
}

func RemoveExternalFile(logicalPath string) error {
	info, err := os.Lstat(logicalPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return WrapReadOnly(logicalPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(logicalPath)
		if err != nil {
			return &ReadOnlyError{Path: logicalPath, Err: fmt.Errorf("broken managed symlink: %w", err)}
		}
		if tinfo, statErr := os.Stat(target); statErr == nil && (hasNoWriteBits(tinfo) || isReadOnlyDir(filepath.Dir(target))) {
			return &ReadOnlyError{Path: logicalPath, Err: fs.ErrPermission}
		}
	} else if hasNoWriteBits(info) || isReadOnlyDir(filepath.Dir(logicalPath)) {
		return &ReadOnlyError{Path: logicalPath, Err: fs.ErrPermission}
	}
	return WrapReadOnly(logicalPath, os.Remove(logicalPath))
}

func PathReadOnly(path string) bool {
	if path == "" {
		return false
	}
	writePath, _, err := ResolveWritePath(path)
	if err != nil {
		return false
	}
	info, err := os.Stat(writePath)
	if err == nil {
		return hasNoWriteBits(info) || isReadOnlyDir(filepath.Dir(writePath))
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return isReadOnlyOS(err)
	}
	for dir := filepath.Dir(writePath); ; {
		dirInfo, statErr := os.Stat(dir)
		if statErr == nil {
			return dirInfo.IsDir() && isReadOnlyDir(dir)
		}
		if !errors.Is(statErr, fs.ErrNotExist) {
			return isReadOnlyOS(statErr)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

package relay

import (
	"errors"
	"io/fs"
	"path/filepath"
)

func PendingRecords(dir string) (total int, err error) {
	var unread error
	err = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			unread = err
			return nil
		}
		if d.IsDir() && d.Name() == deadDir {
			return fs.SkipDir
		}
		if e, ok := parseEntry(d.Name()); ok && d.Type().IsRegular() {
			total += e.records
		}
		return nil
	})
	return total, errors.Join(err, unread)
}

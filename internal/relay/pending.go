package relay

import (
	"io/fs"
	"path/filepath"
)

func PendingRecords(dir string) int {
	total := 0
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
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
	return total
}

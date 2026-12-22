package coach

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestPruneReachesAnExpiredSessionBehindAFullScan(t *testing.T) {
	s := open(t, t.TempDir())
	dir := filepath.Dir(s.path())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range pruneScanEntries + 1 {
		path := filepath.Join(dir, fmt.Sprintf("a~fresh-%04d.json", i))
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, s.Now, s.Now); err != nil {
			t.Fatal(err)
		}
	}
	old := filepath.Join(dir, "zz~expired.json")
	if err := os.WriteFile(old, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := s.Now.Add(-Retention - 1)
	if err := os.Chtimes(old, at, at); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		next := s
		next.ID = fmt.Sprintf("sweep-%d", i)
		next.Compacted()
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("three sweeps left the expired session behind %d fresh ones: %v", pruneScanEntries+1, err)
	}
}

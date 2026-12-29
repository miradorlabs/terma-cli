package antigravity

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBoundedCacheNeverGrowsPastItsCap(t *testing.T) {
	var c boundedCache[string, int]
	for i := range antigravityCacheMax * 3 {
		c.put(fmt.Sprint(i), i)
		if n := len(c.m); n > antigravityCacheMax {
			t.Fatalf("cache holds %d entries, cap %d", n, antigravityCacheMax)
		}
	}
	if v, ok := c.get(fmt.Sprint(antigravityCacheMax*3 - 1)); !ok || v != antigravityCacheMax*3-1 {
		t.Error("the newest entry is missing")
	}
}

func TestSummaryDBStampSeesTheWALAndJournal(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, antigravitySummariesDBName)
	if err := os.WriteFile(db, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := summaryDBStamp(db)
	if err := os.WriteFile(db+"-wal", []byte("w"), 0o600); err != nil {
		t.Fatal(err)
	}
	wal := summaryDBStamp(db)
	if wal == base {
		t.Error("a new WAL did not change the stamp")
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(db+"-wal", later, later); err != nil {
		t.Fatal(err)
	}
	updated := summaryDBStamp(db)
	if updated == wal {
		t.Error("a WAL write did not change the stamp")
	}
	if err := os.WriteFile(db+"-journal", []byte("j"), 0o600); err != nil {
		t.Fatal(err)
	}
	if summaryDBStamp(db) == updated {
		t.Error("a journal did not change the stamp")
	}
}

func TestAntigravityOptsOutOfThePersistentScanCache(t *testing.T) {
	if !(Agent{}).ScanUncacheable() {
		t.Error("ScanUncacheable must be true")
	}
}

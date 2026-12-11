package sqliteread

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSnapshotCacheHitInvalidationAndNoStalePoisoning(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "data.txt")
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}

	cache := NewSnapshotCache[string](2)
	var loads atomic.Int32
	read := func() (string, bool, error) {
		return cache.GetOrLoad(context.Background(), path, false, func(context.Context) (string, error) {
			loads.Add(1)
			b, err := os.ReadFile(path)
			return string(b), err
		})
	}

	got, ok, err := read()
	if err != nil || !ok || got != "v1" || loads.Load() != 1 {
		t.Fatalf("first load = (%q, %v, %v, loads=%d)", got, ok, err, loads.Load())
	}
	got, ok, err = read()
	if err != nil || !ok || got != "v1" || loads.Load() != 1 {
		t.Fatalf("cache hit = (%q, %v, %v, loads=%d)", got, ok, err, loads.Load())
	}

	if err := os.WriteFile(path, []byte("v2-longer"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok, err = cache.GetOrLoad(context.Background(), path, false, func(context.Context) (string, error) {
		loads.Add(1)
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if werr := os.WriteFile(path, []byte("v3-concurrent-write"), 0o600); werr != nil {
			return "", werr
		}
		return string(b), nil
	})
	if err != nil || !ok || got != "v2-longer" {
		t.Fatalf("concurrent write load = (%q, %v, %v)", got, ok, err)
	}

	got, ok, err = read()
	if err != nil || !ok || got != "v3-concurrent-write" {
		t.Fatalf("post-concurrent-write read must not be poisoned = (%q, %v, %v)", got, ok, err)
	}
}

func TestSnapshotCacheLRUEvictionAndConcurrentAccess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	paths := make([]string, 3)
	for i := range paths {
		paths[i] = filepath.Join(dir, string(rune('a'+i))+".txt")
		if err := os.WriteFile(paths[i], []byte{byte('a' + i)}, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cache := NewSnapshotCache[string](2)
	var loads [3]atomic.Int32
	loadIdx := func(i int) string {
		t.Helper()
		v, ok, err := cache.GetOrLoad(context.Background(), paths[i], false, func(context.Context) (string, error) {
			loads[i].Add(1)
			b, err := os.ReadFile(paths[i])
			return string(b), err
		})
		if err != nil || !ok {
			t.Fatalf("loadIdx(%d) = (%q, %v, %v)", i, v, ok, err)
		}
		return v
	}

	loadIdx(0)
	loadIdx(1)
	loadIdx(0)
	if err := os.WriteFile(paths[0], []byte("a-updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(paths[0], future, future)
	if got := loadIdx(0); got != "a-updated" {
		t.Fatalf("updated existing key = %q", got)
	}
	loadIdx(1)
	if loads[1].Load() != 1 {
		t.Fatalf("updating existing key at capacity must not evict sibling; loads[1]=%d", loads[1].Load())
	}

	loadIdx(0)
	loadIdx(2)
	loadIdx(0)
	if loads[0].Load() != 2 {
		t.Fatalf("LRU should evict index 1, keeping index 0; loads[0]=%d", loads[0].Load())
	}

	concPath := filepath.Join(dir, "concurrent.txt")
	if err := os.WriteFile(concPath, []byte("shared"), 0o600); err != nil {
		t.Fatal(err)
	}
	concCache := NewSnapshotCache[string](4)
	var concLoads atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, ok, err := concCache.GetOrLoad(context.Background(), concPath, false, func(context.Context) (string, error) {
				concLoads.Add(1)
				time.Sleep(5 * time.Millisecond)
				b, err := os.ReadFile(concPath)
				return string(b), err
			})
			if err != nil || !ok || v != "shared" {
				t.Errorf("concurrent GetOrLoad = (%q, %v, %v)", v, ok, err)
			}
		}()
	}
	wg.Wait()
	if concLoads.Load() != 1 {
		t.Fatalf("singleflight expected 1 load across 16 goroutines, got %d", concLoads.Load())
	}

	panicPath := filepath.Join(dir, "panic.txt")
	if err := os.WriteFile(panicPath, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { _ = recover() }()
		_, _, _ = concCache.GetOrLoad(context.Background(), panicPath, false, func(context.Context) (string, error) {
			panic("boom")
		})
	}()
	v, ok, err := concCache.GetOrLoad(context.Background(), panicPath, false, func(context.Context) (string, error) {
		return "recovered", nil
	})
	if err != nil || !ok || v != "recovered" {
		t.Fatalf("post-panic GetOrLoad = (%q, %v, %v), want (recovered, true, nil)", v, ok, err)
	}
}

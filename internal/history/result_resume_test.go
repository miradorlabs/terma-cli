package history

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestResultParserUpgradeRescan(t *testing.T) {
	reg, srcs := historySources(t)
	drivers := conformanceDrivers()
	for _, src := range srcs {
		t.Run(src.Name(), func(t *testing.T) {
			if runtime.GOOS == "windows" && !reg.IsSupported(src.Name()) {
				t.Skip("unsupported on windows")
			}
			drv := drivers[src.Name()]
			e := newConfEnv(t, src, drv)
			drv.session(e, "RC", e.repoA)
			files := e.discover()
			if len(files) == 0 {
				t.Fatal("fixture not discovered")
			}
			store, err := OpenStoreForUpload(e.stateDir, "acc1", "default")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			scan := func() (string, int, int) {
				cache := newScanCache(Options{worktrees: map[string]worktreeOrigin{}, store: store}, e.now)
				resolver := newCwdResolver(conformanceRoutingState(e.now), "", false, "", "", e.now)
				scans := scanHistoryFiles(context.Background(), src, files, nil, resolver, func(bool) bool { return true }, cache)
				defer scans.stop()
				out := make([]fileScan, len(files))
				for i := range files {
					out[i] = scans.get(i)
				}
				cache.finish(false)
				return routedRecords(out), cache.hits, cache.misses
			}
			initial, _, cold := scan()
			if _, err := store.db.Exec("UPDATE scan_cache SET parser_version = ?", scanCacheParserVersion-1); err != nil {
				t.Fatal(err)
			}
			upgraded, hits, misses := scan()
			warm, nextHits, nextMisses := scan()
			t.Logf("original misses=%d upgrade misses=%d warm hits=%d warm misses=%d", cold, misses, nextHits, nextMisses)
			if initial != upgraded || warm != initial || hits != 0 || misses != cold || nextMisses != 0 || nextHits != cold {
				t.Fatal("unexpected cache invalidation or routing change")
			}
		})
	}
}

func TestResultAdmissionFlipRestartsCheckpoint(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.Name() != "claude" && src.Name() != "codex" {
			continue
		}
		t.Run(src.Name(), func(t *testing.T) {
			e := newConfEnv(t, src, conformanceDrivers()[src.Name()])
			sid := confID("RF", 1)
			target := filepath.Join(e.repoA, "input")
			e.write(target, "")
			const first = "CHUNK_00_"
			const marker = "admitted-read"
			large := strings.Repeat("x", 300000)
			if src.Name() == "claude" {
				const ts = "2026-11-24T12:00:00Z"
				use := []any{map[string]any{"type": "tool_use", "id": first, "name": "Read", "input": map[string]string{"path": target}}}
				e.write(claudeConfPath(e, "RF", sid)+".jsonl", confLines(
					claudeConfAssistant(sid, e.repoA, ts, "r1", "tool_use", 1, use),
					claudeConfUser(sid, e.repoA, ts, claudeConfResult(first, marker)),
					claudeConfAssistant(sid, e.repoA, ts, "r2", "tool_use", 1, claudeConfToolUse("CHUNK_01_", "qa")),
					claudeConfUser(sid, e.repoA, ts, claudeConfResult("CHUNK_01_", large))))
			} else {
				newCodexConfRollout(e).meta(sid, e.repoA, nil).add("response_item", map[string]any{"type": "function_call", "name": "read_file", "call_id": first, "arguments": confJSON(map[string]string{"path": target})}).result(first, marker).call("CHUNK_01_", "exec_command", "qa").result("CHUNK_01_", large).write(e, sid)
			}
			rig := newChunkRig(t)
			opts := uploadOpts(e.stateDir, singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true), rig.srv, e.now, src)
			opts.Filter = confFilter()
			opts.ConsentFor = selectedAgents(src.Name())
			opts.Transport.InitialBackoff = time.Millisecond
			opts.Transport.MaxBackoff = time.Millisecond
			opts.Transport.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
			rig.okBudget.Store(1)
			runChunked(t, opts)
			if len(rig.posted) != 1 || !strings.Contains(rig.posted[0], marker) || !strings.Contains(rig.posted[0], first) {
				t.Fatal("first admitted result missing")
			}
			if loadQueueState(t, e.stateDir).InProgress[SessionKey(src.SourceSystem(), sid)].AckedChunks != 1 {
				t.Fatal("missing checkpoint")
			}
			rig.chunksPosted()
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			rig.okBudget.Store(10)
			sum, starts := runChunked(t, opts)
			if starts != 1 || sum.SentSessions != 1 || len(rig.posted) < 1 || !strings.Contains(rig.posted[0], first) || strings.Contains(strings.Join(rig.posted, ""), marker) {
				t.Fatal("replay did not restart with denied result removed")
			}
			t.Logf("replayed chunks=%d records=%d", len(rig.posted), sum.SentRecords)
			if done := loadQueueState(t, e.stateDir); !done.IsDone(SessionKey(src.SourceSystem(), sid)) {
				t.Fatal("checkpoint did not converge")
			}
			rig.chunksPosted()
			runChunked(t, opts)
			if len(rig.posted) != 0 {
				t.Fatalf("resent %d completed chunks", len(rig.posted))
			}
		})
	}
}

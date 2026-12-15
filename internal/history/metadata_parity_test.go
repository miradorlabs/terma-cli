package history

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type metaView struct {
	SourceSystem       string
	SessionID          string
	Cwd                string
	FallbackRepoURL    string
	FallbackBranch     string
	UnverifiedRepo     bool
	RequiresCheckout   bool
	ExpectedOutsideGit bool
	RecordCount        int
	StreamOffsets      string
}

func metaViewOf(s agents.HistorySegment) metaView {
	return metaView{
		SourceSystem: s.SourceSystem, SessionID: s.SessionID, Cwd: s.Cwd,
		FallbackRepoURL: s.FallbackRepoURL, FallbackBranch: s.FallbackBranch,
		UnverifiedRepo: s.UnverifiedRepo, RequiresCheckout: s.RequiresCheckout, ExpectedOutsideGit: s.ExpectedOutsideGit,
		RecordCount: s.RecordCount, StreamOffsets: fmt.Sprint(maps.Collect(maps.All(s.StreamOffsets))),
	}
}

func readMeta(t *testing.T, src agents.HistorySource, f agents.HistoryFile, opts agents.HistoryReadOptions) ([]metaView, bool) {
	t.Helper()
	var out []metaView
	payload := false
	err := src.ReadHistory(context.Background(), f, opts, func(s agents.HistorySegment) error {
		out = append(out, metaViewOf(s))
		payload = payload || s.NativeLogs != nil || s.NativeTraces != nil || s.SupplementalLogs != nil
		return nil
	})
	if err != nil {
		t.Fatalf("%s/%s read: %v", f.SourceSystem, f.SessionID, err)
	}
	return out, payload
}

func TestScanOnlyMatchesFullRead(t *testing.T) {
	reg, srcs := historySources(t)
	drivers := conformanceDrivers()
	covered := 0
	for _, src := range srcs {
		drv, ok := drivers[src.Name()]
		if !ok {
			t.Errorf("%s: no conformance driver", src.Name())
			continue
		}
		covered++
		t.Run(src.Name(), func(t *testing.T) {
			if runtime.GOOS == "windows" && !reg.IsSupported(src.Name()) {
				t.Skip("unsupported on windows")
			}
			e := newConfEnv(t, src, drv)
			drv.session(e, "MA", e.repoA)
			drv.session(e, "MB", e.repoB)
			if drv.fork != nil && drv.caps.fork {
				drv.fork(e, "MF")
			}
			if drv.subagent != nil && drv.caps.subagent {
				drv.subagent(e, "MS")
			}
			if drv.split != nil && drv.caps.multiCwd {
				drv.split(e, "MX")
			}
			files := e.discover()
			if len(files) == 0 {
				t.Fatal("no history discovered")
			}
			admit := e.admitA()
			present := func(string) bool { return true }
			segs := 0
			for _, f := range files {
				for _, supp := range []bool{false, true} {
					full, _ := readMeta(t, src, f, agents.HistoryReadOptions{IncludeSupplemental: supp, AdmitPath: admit, ParentPresent: present})
					meta, payload := readMeta(t, src, f, agents.HistoryReadOptions{IncludeSupplemental: supp, AdmitPath: admit, ParentPresent: present, ScanOnly: true})
					if payload {
						t.Errorf("%s supplemental=%v: metadata-only read carried a payload", f.SessionID, supp)
					}
					if fmt.Sprint(full) != fmt.Sprint(meta) {
						t.Errorf("%s supplemental=%v:\n full %+v\n meta %+v", f.SessionID, supp, full, meta)
					}
					segs += len(full)
				}
			}
			if segs == 0 {
				t.Error("no segments compared")
			}
		})
	}
	if covered < 9 {
		t.Errorf("covered %d harnesses, want all 9", covered)
	}
}

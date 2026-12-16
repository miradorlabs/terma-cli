package history

import (
	"context"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type parentRoutes map[string]map[string]RouteTarget

func newParentRoutes(files []agents.HistoryFile) parentRoutes {
	parents := parentRoutes{}
	for _, f := range files {
		if f.RequireParentRoute {
			parents[f.ParentSessionID] = nil
		}
	}
	return parents
}

func (parents parentRoutes) record(id string, scan fileScan) {
	if _, referenced := parents[id]; !referenced {
		return
	}
	routes := map[string]RouteTarget{}
	if scan.err == nil {
		for _, seg := range scan.segs {
			if seg.ok {
				routes[seg.target.Project.EnrollmentID] = seg.target
			}
		}
	}
	parents[id] = routes
}

func (parents parentRoutes) forEnrollment(eid string) func(string) (RouteTarget, bool) {
	return func(id string) (RouteTarget, bool) {
		target, ok := parents[id][eid]
		return target, ok
	}
}

func (sp *routeSessionPlan) allowsParent(id string) bool {
	if sp.parentRoute == nil {
		return !sp.file.RequireParentRoute
	}
	_, ok := sp.parentRoute(id)
	return ok
}

func (sp *routeSessionPlan) parentsValid(ctx context.Context, worktrees map[string]worktreeOrigin) bool {
	if sp.parentRoute == nil {
		return true
	}
	for _, id := range ancestorIDs(sp) {
		target, _ := sp.parentRoute(id)
		seg := agents.HistorySegment{SourceSystem: sp.file.SourceSystem, SessionID: id, Cwd: target.Checkout.Cwd}
		switch {
		case target.recovered:
			if !worktrees[worktreeKey(seg.Cwd)].verified(ctx, seg) {
				return false
			}
		case target.Location.Kind == routing.Unknown:
			if !missingUnclaimed(ctx, seg, worktrees) {
				return false
			}
		default:
			if target.Checkout.Root == "" {
				seg.FallbackRepoURL = target.Checkout.Remote
			}
			loc, _, reason := locateSegmentCheckout(ctx, seg)
			if reason != "" || loc.Kind != target.Location.Kind || !strings.EqualFold(loc.Repository, target.Location.Repository) {
				return false
			}
		}
	}
	return true
}

func referencedParentIDs(listed []string, queues ...[]*routeSessionPlan) []string {
	seen := map[string]bool{}
	for _, id := range listed {
		seen[id] = true
	}
	var out []string
	for _, queue := range queues {
		for _, sp := range queue {
			for _, id := range ancestorIDs(sp) {
				if !seen[id] {
					seen[id] = true
					out = append(out, id)
				}
			}
		}
	}
	return out
}

func ancestorIDs(sp *routeSessionPlan) []string {
	return lineage(sp, sp.allowsParent)
}

func lineage(sp *routeSessionPlan, allowed func(string) bool) []string {
	family := make(map[string]agents.HistoryFile, len(sp.companions))
	for _, c := range sp.companions {
		family[c.SessionID] = c
	}
	seen := map[string]bool{sp.file.SessionID: true}
	var out []string
	for cur := sp.file; !cur.OneWayParent && cur.ParentSessionID != "" && !seen[cur.ParentSessionID]; {
		id := cur.ParentSessionID
		if allowed != nil && !allowed(id) {
			break
		}
		seen[id] = true
		out = append(out, id)
		next, known := family[id]
		if !known {
			break
		}
		cur = next
	}
	return out
}

func heldThroughAncestor(sp *routeSessionPlan, held HeldSet, uploadedHere func(key string) bool) bool {
	for _, id := range ancestorIDs(sp) {
		if held.Contains(sp.file.SourceSystem, id) && !uploadedHere(SessionKey(sp.file.SourceSystem, id)) {
			return true
		}
	}
	return false
}

func uploadedHereBy(st *RouteState, resumeQueue []*routeSessionPlan) func(key string) bool {
	resuming := make(map[string]bool, len(resumeQueue))
	for _, sp := range resumeQueue {
		resuming[sp.key] = true
	}
	return func(key string) bool {
		return st.IsDone(key) || st.IsInProgress(key) || resuming[key] || !st.Failed[key].SourceModTime.IsZero()
	}
}

func parentPresentFor(st *RouteState, held HeldSet, sourceSystem string) func(string) bool {
	return func(parentID string) bool {
		if parentID == "" {
			return false
		}
		return st.IsDone(SessionKey(sourceSystem, parentID)) || held.Contains(sourceSystem, parentID)
	}
}

func parentKey(sp *routeSessionPlan) string {
	if sp.file.ParentSessionID == "" || sp.file.ParentSessionID == sp.file.SessionID {
		return ""
	}
	return SessionKey(sp.file.SourceSystem, sp.file.ParentSessionID)
}

func orderParentsFirst(plans []*routeSessionPlan) []*routeSessionPlan {
	byKey := make(map[string]*routeSessionPlan, len(plans))
	for _, sp := range plans {
		byKey[sp.key] = sp
	}
	out := make([]*routeSessionPlan, 0, len(plans))
	state := map[string]int{}
	var visit func(sp *routeSessionPlan)
	visit = func(sp *routeSessionPlan) {
		if state[sp.key] != 0 {
			return
		}
		state[sp.key] = 1
		if parent := byKey[parentKey(sp)]; parent != nil {
			visit(parent)
		}
		state[sp.key] = 2
		out = append(out, sp)
	}
	for _, sp := range plans {
		visit(sp)
	}
	return out
}

func deferChildrenOfUploads(resume, upload []*routeSessionPlan) ([]*routeSessionPlan, []*routeSessionPlan) {
	uploading := map[string]bool{}
	for _, sp := range upload {
		uploading[sp.key] = true
	}
	var deferred []*routeSessionPlan
	kept := slices.DeleteFunc(slices.Clone(resume), func(sp *routeSessionPlan) bool {
		if uploading[parentKey(sp)] {
			uploading[sp.key] = true
			deferred = append(deferred, sp)
			return true
		}
		return false
	})
	if len(deferred) == 0 {
		return resume, upload
	}
	return kept, orderParentsFirst(slices.Concat(upload, deferred))
}

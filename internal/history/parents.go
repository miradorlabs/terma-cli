package history

import "slices"

func referencedParentIDs(listed []string, queues ...[]*routeSessionPlan) []string {
	seen := map[string]bool{}
	for _, id := range listed {
		seen[id] = true
	}
	var out []string
	for _, queue := range queues {
		for _, sp := range queue {
			if id := sp.file.ParentSessionID; id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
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

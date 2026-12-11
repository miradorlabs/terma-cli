package history

import (
	"sync"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type familyRing struct {
	ring []agents.HistoryFile
	pos  map[string]int
}

type familyIndex struct {
	bySession map[string]agents.HistoryFile
	children  map[string][]agents.HistoryFile
	mu        sync.Mutex
	byRoot    map[string]*familyRing
}

func newFamilyIndex(files []agents.HistoryFile) *familyIndex {
	return &familyIndex{bySession: indexBySession(files), children: buildChildrenMap(files), byRoot: map[string]*familyRing{}}
}

func (x *familyIndex) familyRoot(f agents.HistoryFile) (string, bool) {
	seen := map[string]bool{f.SessionID: true}
	cur := f
	for cur.ParentSessionID != "" && !cur.OneWayParent {
		parent, ok := x.bySession[cur.ParentSessionID]
		if !ok {
			break
		}
		if seen[parent.SessionID] {
			return "", false
		}
		seen[parent.SessionID] = true
		cur = parent
	}
	return cur.SessionID, true
}

func (x *familyIndex) companions(f agents.HistoryFile) []agents.HistoryFile {
	if (f.ParentSessionID == "" || f.OneWayParent) && len(x.children[f.SessionID]) == 0 {
		return nil
	}
	root, ok := x.familyRoot(f)
	if !ok {
		return collectFamily(f, x.bySession, x.children)
	}
	x.mu.Lock()
	r := x.byRoot[root]
	if r == nil {
		r = x.buildRing(root, f)
		x.byRoot[root] = r
	}
	x.mu.Unlock()
	i, ok := r.pos[f.SessionID]
	if !ok {
		return collectFamily(f, x.bySession, x.children)
	}
	n := len(r.ring) / 2
	if n <= 1 {
		return nil
	}
	return r.ring[i+1 : i+n : i+n]
}

func (x *familyIndex) buildRing(rootID string, f agents.HistoryFile) *familyRing {
	start, ok := x.bySession[rootID]
	if !ok || rootID == f.SessionID {
		start = f
	}
	var members []agents.HistoryFile
	visited := map[string]bool{}
	for queue := []agents.HistoryFile{start}; len(queue) > 0; {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur.SessionID] {
			continue
		}
		visited[cur.SessionID] = true
		members = append(members, cur)
		queue = append(queue, x.children[cur.SessionID]...)
	}
	r := &familyRing{ring: make([]agents.HistoryFile, 0, 2*len(members)), pos: make(map[string]int, len(members))}
	r.ring = append(append(r.ring, members...), members...)
	for i, m := range members {
		r.pos[m.SessionID] = i
	}
	return r
}

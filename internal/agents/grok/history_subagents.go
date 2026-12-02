package grok

import (
	"os"

	"github.com/miradorlabs/terma-cli/internal/session"
)

func (r *grokReplay) linkedChild(id string) bool {
	if r.launched[id] {
		return true
	}
	if r.dir == nil {
		return false
	}
	_, ok := childMeta(r.dir, r.id, id)
	return ok
}

func childMeta(dir *os.Root, parentID, childID string) (grokMeta, bool) {
	if !session.ValidID(childID) {
		return grokMeta{}, false
	}
	sub, err := openGrokDir(dir, grokSubagents)
	if err != nil {
		return grokMeta{}, false
	}
	defer func() { _ = sub.Close() }()
	cdir, err := openGrokDir(sub, childID)
	if err != nil {
		return grokMeta{}, false
	}
	defer func() { _ = cdir.Close() }()
	meta, _, err := readGrokMeta(cdir)
	if err != nil || meta.ParentSessionID != parentID || meta.ChildSessionID != childID {
		return grokMeta{}, false
	}
	return meta, true
}

func parentMeta(root *os.Root, rootPath, parentID, childID string) grokMeta {
	ploc, err := locateGrokSession(root, rootPath, parentID)
	if err != nil {
		return grokMeta{}
	}
	defer ploc.close()
	meta, _ := childMeta(ploc.dir, parentID, childID)
	return meta
}

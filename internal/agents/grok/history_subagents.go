package grok

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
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

func parentMeta(root *os.Root, rootPath string, file agents.HistoryFile) grokMeta {
	if len(file.ExtraPaths) == 0 {
		return grokMeta{}
	}
	rel, err := filepath.Rel(rootPath, filepath.Clean(file.ExtraPaths[len(file.ExtraPaths)-1]))
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if err != nil || len(parts) != 5 || parts[1] != file.ParentSessionID || parts[2] != grokSubagents || parts[3] != file.SessionID || parts[4] != grokMetaName {
		return grokMeta{}
	}
	group, err := openGrokDir(root, parts[0])
	if err != nil {
		return grokMeta{}
	}
	defer func() { _ = group.Close() }()
	pdir, err := openGrokDir(group, parts[1])
	if err != nil {
		return grokMeta{}
	}
	defer func() { _ = pdir.Close() }()
	meta, _ := childMeta(pdir, file.ParentSessionID, file.SessionID)
	return meta
}

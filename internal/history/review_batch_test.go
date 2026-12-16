//go:build historyupload_qa && !windows

package history

import (
	"context"
	"testing"
	"time"
)

func TestUploadV2FreshDatabaseGuard(t *testing.T) {
	for _, mode := range []string{"moved", "busy", "deleted", "stale"} {
		t.Run(mode, func(t *testing.T) {
			e, c, o := vectorFixture(t, "opencode")
			openCodeConfSession(e, "one", e.repoA)
			id := openCodeConfSession(e, "two", e.repoA).id
			db := openCodeConfRig(e)
			rejected := false
			o.Holdings = guardProbe(func(ctx context.Context, ids []string) error {
				guard := ctx.Value(holdingsGuardKey{}).(*holdingsGuard)
				if len(ids) != 2 {
					t.Fatal("expected both sessions")
				}
				if err := guard.check(ctx, ids); err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "moved":
					db.exec("UPDATE session SET directory=? WHERE id=?", e.repoB, id)
				case "busy":
					db.exec("UPDATE session SET time_compacting=? WHERE id=?", time.Now().UnixMilli(), id)
				case "deleted":
					db.exec("DELETE FROM session WHERE id=?", id)
				case "stale":
					db.exec("UPDATE session SET time_compacting=? WHERE id=?", time.Now().Add(-25*time.Hour).UnixMilli(), id)
				}
				err := guard.check(ctx, ids)
				rejected = err != nil
				return err
			})
			sum, err := Upload(t.Context(), o)
			if err != nil || !rejected || len(sum.ProjectIssues) != 1 || len(c.bodies) != 0 || len(c.ends) != 0 {
				t.Fatalf("stale batch accepted, rejected=%v err=%v", rejected, err)
			}
		})
	}
}

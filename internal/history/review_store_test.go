package history

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func seedReview(t *testing.T, s *Store, project string, n int) string {
	t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	if err := s.initReview(); err != nil {
		t.Fatal(err)
	}
	err := s.write(true, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_runs(run,request,intent,enrollment,project,authority,sources,cutoff,sequence,total,excluded,remaining) VALUES(?,?,'all',?,?,'authority','["claude"]','',1,?,0,?)`, id, id, project, project, n, n); err != nil {
			return err
		}
		for i := 1; i <= n; i++ {
			if _, err := tx.ExecContext(ctx, `INSERT INTO review_slots(run,rank,source,root) VALUES(?,?,'claude',?)`, id, i, i); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO review_members(run,rank,ordinal,enrollment,member,fingerprint,parent,stamp,target) VALUES(?,?,1,?,?,'stamp','','v',?)`, id, i, project, i, TargetChunkBytes); err != nil {
				return err
			}
		}
		return closeReady(ctx, tx, id, storeNow)
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func readNotice(t *testing.T, s *Store, run string) []byte {
	t.Helper()
	var data []byte
	if err := s.db.QueryRowContext(t.Context(), `SELECT notice FROM review_runs WHERE run=?`, run).Scan(&data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestReviewRequestReplay(t *testing.T) {
	for _, tc := range []struct {
		name          string
		last, changed bool
		ack           reviewAck
		want          disposition
	}{
		{"changed terminal", true, true, reviewAck{}, uncertain},
		{"changed prefix", false, true, reviewAck{}, untracked},
		{"lost then untracked", true, false, reviewAck{}, uncertain},
		{"no witness", true, false, reviewAck{tracked: true}, untracked},
		{"confirmed", true, false, reviewAck{tracked: true, witness: true}, sent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s := openTestStore(t, dir)
			id := seedReview(t, s, "a", 1)
			ch := Chunk{Path: otlpLogsPath, Body: []byte("one")}
			f, err := s.transfer(t.Context(), "a", "1")
			if err != nil || f == nil {
				t.Fatal(err)
			}
			hdr, err := f.prepare("1", ch, tc.last)
			if err != nil || hdr == "" {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openTestStore(t, dir)
			f, err = s.transfer(t.Context(), "a", "1")
			if err != nil || f == nil {
				t.Fatal(err)
			}
			if tc.changed {
				ch.Body = []byte("two")
			}
			got, err := f.prepare("1", ch, tc.last)
			if err != nil || tc.changed && got != "" || !tc.changed && got != hdr {
				t.Fatal("replayed a changed request", err)
			}
			if err := s.write(true, func(ctx context.Context, tx *sql.Tx) error {
				if err := f.advance(ctx, tx, tc.ack, storeNow); err != nil {
					return err
				}
				return finishMember(ctx, tx, "a", "1", untracked, storeNow)
			}); err != nil {
				t.Fatal(err)
			}
			b := readNotice(t, s, id)
			if len(b) != endLength || binary.BigEndian.Uint32(b[17+4*tc.want:]) != 1 {
				t.Fatalf("wrong close %x", b)
			}
		})
	}
}

func TestReviewCloseAtomic(t *testing.T) {
	dir := t.TempDir()
	s := openTestStore(t, dir)
	a := seedReview(t, s, "a", 2)
	b := seedReview(t, s, "b", 0)
	want := readNotice(t, s, b)
	if len(want) != endLength || readNotice(t, s, a) != nil {
		t.Fatal("project leakage")
	}
	settle := func(key string, d disposition) error {
		return s.write(true, func(ctx context.Context, tx *sql.Tx) error {
			return finishMember(ctx, tx, "a", key, d, time.Now())
		})
	}
	if err := settle("1", skipped); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(t.Context(), `CREATE TRIGGER fail_close BEFORE UPDATE OF notice ON review_runs BEGIN SELECT RAISE(ABORT,'write fault'); END`); err != nil {
		t.Fatal(err)
	}
	if err := settle("2", failed); err == nil {
		t.Fatal("expected fault")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, dir)
	if readNotice(t, s, a) != nil {
		t.Fatal("closed across rollback")
	}
	if _, err := s.db.ExecContext(t.Context(), `DROP TRIGGER fail_close`); err != nil {
		t.Fatal(err)
	}
	if err := settle("2", failed); err != nil {
		t.Fatal(err)
	}
	got := readNotice(t, s, a)
	if len(got) != endLength || got[28] != 1 || got[32] != 1 || !bytes.Equal(want, readNotice(t, s, b)) {
		t.Fatalf("wrong notice %x", got)
	}
	s.FenceAndClose()
	if err := settle("1", failed); !errors.Is(err, ErrYielded) {
		t.Fatal(err)
	}
}

func TestReviewPlansUseDiskIndexes(t *testing.T) {
	s := openTestStore(t, t.TempDir())
	if err := s.initReview(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(t.Context(), stageSchema); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{groupInventory, assignSlots, assignMembers,
		"SELECT member FROM review_stage WHERE enrollment=? AND skip='' AND resume=0 AND member>? ORDER BY member LIMIT 256",
		"SELECT member FROM review_stage WHERE enrollment=? AND source=? AND root=? ORDER BY depth,member",
		"SELECT source,root FROM review_groups WHERE enrollment=? AND (existing,sequence,source,root)>(?,?,?,?) ORDER BY existing,sequence,source,root LIMIT 64"} {
		args := make([]any, strings.Count(stmt, "?"))
		rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+stmt, args...)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			t.Log(detail)
			if strings.Contains(detail, "TEMP B-TREE") {
				t.Error(detail, stmt)
			}
		}
		if err := closeRows(rows); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReviewFallbackWhilePreparing(t *testing.T) {
	for _, caseName := range []string{"unsent", "lost", "restart"} {
		t.Run(caseName, func(t *testing.T) {
			s := openTestStore(t, t.TempDir())
			run := seedReview(t, s, "a", 1)
			f, err := s.transfer(t.Context(), "a", "1")
			if err != nil || f == nil {
				t.Fatal(err)
			}
			r := &reviewSend{family: f, key: "1", chunk: Chunk{Path: otlpLogsPath, Body: []byte("data")}, last: true, member: &reviewMember{seal: func(context.Context) (bool, error) { return true, nil }}}
			if h, err := r.header(t.Context(), otlpLogsPath, true); err != nil || h == "" {
				t.Fatal(err)
			}
			switch caseName {
			case "lost":
				if err := r.response(postResult{}, errors.New("lost response")); err != nil {
					t.Fatal(err)
				}
			case "restart":
				r.family, err = s.transfer(t.Context(), "a", "1")
				if err != nil || r.family == nil {
					t.Fatal(err)
				}
			}
			if h, err := r.header(t.Context(), legacyOTLPLogsPath, true); err != nil || h != "" {
				t.Fatal(err)
			}
			var possible bool
			err = s.db.QueryRowContext(t.Context(), "SELECT possible FROM review_slots WHERE run=? AND lost=1 AND terminal=0", run).Scan(&possible)
			if err != nil || possible != (caseName != "unsent") {
				t.Fatal(err, possible)
			}
		})
	}
}

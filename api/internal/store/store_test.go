package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func mustCreate(t *testing.T, s *Store, it Item, now int64) Item {
	t.Helper()
	if err := s.Create(context.Background(), &it, now); err != nil {
		t.Fatal(err)
	}
	return it
}

func mustSave(t *testing.T, s *Store, it *Item, now int64) {
	t.Helper()
	if err := s.Save(context.Background(), it, now); err != nil {
		t.Fatal(err)
	}
}

func TestCreateDuplicateAndLifecycle(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	it := mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "k1"}, 100)
	if it.ID == 0 || it.State != StatePending || it.Stage != StageSubmit || it.PendingSince != 100 {
		t.Fatalf("create: %+v", it)
	}
	dup := Item{Kind: "magnet", Source: "m", Key: "k1"}
	if err := s.Create(ctx, &dup, 101); !errors.Is(err, ErrDuplicate) || dup.ID != it.ID {
		t.Fatalf("duplicate: %+v %v", dup, err)
	}

	// Once finished, the same key can be queued again.
	it.State, it.FinishedAt = StateDone, 150
	mustSave(t, s, &it, 150)
	again := mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "k1"}, 200)
	if again.ID == it.ID {
		t.Fatal("re-create after done should make a new item")
	}

	due, err := s.Due(ctx, 200)
	if err != nil || len(due) != 1 || due[0].ID != again.ID {
		t.Fatalf("due: %+v %v", due, err)
	}
}

func TestSaveNeverOverwritesANonPendingItem(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	it := mustCreate(t, s, Item{Kind: "link", Source: "l", Key: "k"}, 0)
	stale := it // a worker's copy, loaded while pending

	// The cleaner fails it meanwhile.
	if _, _, err := s.Reap(ctx, 10, 5, 0); err != nil {
		t.Fatal(err)
	}
	stale.Stage = StageWait
	if err := s.Save(ctx, &stale, 11); !errors.Is(err, ErrNotFound) {
		t.Fatalf("save over a failed item: %v", err)
	}
	if got, _ := s.Get(ctx, it.ID); got.State != StateFailed {
		t.Fatalf("worker overwrote the cleaner: %+v", got)
	}
}

func TestRelaunch(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	it := mustCreate(t, s, Item{Kind: "link", Source: "l", Key: "k"}, 1)

	if err := s.Relaunch(ctx, it.ID, 5); !errors.Is(err, ErrConflict) {
		t.Fatalf("relaunch pending: %v", err)
	}
	if err := s.Relaunch(ctx, 999, 5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("relaunch unknown: %v", err)
	}
	it.State, it.Attempts, it.LastError, it.FinishedAt = StateFailed, 5, "boom", 10
	mustSave(t, s, &it, 10)
	if err := s.Relaunch(ctx, it.ID, 20); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, it.ID)
	if got.State != StatePending || got.Attempts != 0 || got.LastError != "" || got.NextAttemptAt != 20 || got.FinishedAt != 0 || got.PendingSince != 20 {
		t.Fatalf("after relaunch: %+v", got)
	}
}

// Regression: a relaunched item older than the pending timeout used to be
// failed again by the next cleanup, because the timeout counted from creation.
func TestRelaunchRestartsThePendingTimeout(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	const day = int64(86400)
	it := mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "k"}, 0)
	it.State, it.FinishedAt = StateFailed, day
	mustSave(t, s, &it, day)

	now := 5 * day
	if err := s.Relaunch(ctx, it.ID, now); err != nil {
		t.Fatal(err)
	}
	expired, _, err := s.Reap(ctx, now+60, now+60-3*day, now+60-7*day)
	if err != nil || expired != 0 {
		t.Fatalf("relaunched item expired again: expired=%d err=%v", expired, err)
	}
	if got, _ := s.Get(ctx, it.ID); got.State != StatePending {
		t.Fatalf("state = %s", got.State)
	}
}

func TestRelaunchAll(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for i, k := range []string{"a", "b", "c"} {
		it := mustCreate(t, s, Item{Kind: "link", Source: k, Key: k}, 0)
		if i < 2 {
			it.State, it.FinishedAt = StateFailed, 1
			mustSave(t, s, &it, 1)
		}
	}
	n, err := s.RelaunchAll(ctx, 50)
	if err != nil || n != 2 {
		t.Fatalf("relaunched %d, err %v", n, err)
	}
	due, _ := s.Due(ctx, 50)
	if len(due) != 3 {
		t.Fatalf("due after relaunch all: %d", len(due))
	}
}

func TestSentFilesDelaysAndDeleteCascade(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	it := mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "k"}, 1)

	if err := s.SetDelay(ctx, it.ID, "b", "d1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDelay(ctx, it.ID, "b", "d2"); err != nil { // upsert
		t.Fatal(err)
	}
	if d, _ := s.Delays(ctx, it.ID); d["b"] != "d2" || len(d) != 1 {
		t.Fatalf("delays: %v", d)
	}
	for _, f := range []string{"a", "a", "b"} {
		if err := s.MarkSent(ctx, it.ID, f); err != nil {
			t.Fatal(err)
		}
	}
	if d, _ := s.Delays(ctx, it.ID); len(d) != 0 {
		t.Fatalf("sending a file should clear its delay: %v", d)
	}
	if got, _ := s.Get(ctx, it.ID); got.FilesSent != 2 {
		t.Fatalf("filesSent = %d", got.FilesSent)
	}
	if err := s.SetDelay(ctx, it.ID, "c", "d3"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, it.ID); err != nil {
		t.Fatal(err)
	}
	sent, _ := s.SentFiles(ctx, it.ID)
	delays, _ := s.Delays(ctx, it.ID)
	if len(sent) != 0 || len(delays) != 0 {
		t.Fatal("sent files and delays should cascade on delete")
	}
	if err := s.Delete(ctx, it.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestReap(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	old := mustCreate(t, s, Item{Kind: "link", Source: "old", Key: "old"}, 100)       // stuck pending
	fresh := mustCreate(t, s, Item{Kind: "link", Source: "fresh", Key: "fresh"}, 900) // recent pending
	done := mustCreate(t, s, Item{Kind: "link", Source: "done", Key: "done"}, 100)
	done.State, done.FinishedAt = StateDone, 200
	mustSave(t, s, &done, 200)
	failed := mustCreate(t, s, Item{Kind: "link", Source: "failed", Key: "failed"}, 100)
	failed.State, failed.FinishedAt = StateFailed, 950
	mustSave(t, s, &failed, 950)

	// now=1000; pending since before 500 expire; finished before 600 are deleted.
	expired, deleted, err := s.Reap(ctx, 1000, 500, 600)
	if err != nil || expired != 1 || deleted != 1 {
		t.Fatalf("reap: expired=%d deleted=%d err=%v", expired, deleted, err)
	}
	if _, err := s.Get(ctx, done.ID); !errors.Is(err, ErrNotFound) {
		t.Error("old done item should be deleted")
	}
	if g, _ := s.Get(ctx, old.ID); g.State != StateFailed || g.LastError == "" {
		t.Errorf("stuck item should be failed: %+v", g)
	}
	if g, _ := s.Get(ctx, fresh.ID); g.State != StatePending {
		t.Errorf("fresh item should stay pending: %+v", g)
	}
	if _, err := s.Get(ctx, failed.ID); err != nil {
		t.Error("recent failed item should be kept")
	}
}

func TestMigrationsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	for i := range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		_ = s.Close()
	}
}

// A database created by the first release must upgrade in place.
func TestUpgradeFromVersion1(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, migrations[0]+`;
		insert into items (kind, source, key, next_attempt_at, created_at, updated_at) values ('link', 'l', 'k', 7, 7, 7);
		pragma user_version = 1;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	due, err := s.Due(ctx, 100)
	if err != nil || len(due) != 1 || due[0].PendingSince != 7 {
		t.Fatalf("after upgrade: %+v %v", due, err)
	}
}

func TestStats(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	for i, k := range []string{"a", "b", "c"} {
		it := Item{Kind: "magnet", Source: k, Key: k}
		if err := s.Create(ctx, &it, int64(100+i)); err != nil {
			t.Fatal(err)
		}
		if i == 2 { // done, and no longer due
			it.State, it.Stage, it.FinishedAt = StateDone, StageDispatch, 200
			if err := s.Save(ctx, &it, 200); err != nil {
				t.Fatal(err)
			}
		}
	}
	st, err := s.Stats(ctx, 101)
	if err != nil {
		t.Fatal(err)
	}
	if n := st.Items[StateStage{StatePending, StageSubmit}]; n != 2 {
		t.Errorf("pending/submit = %d, want 2", n)
	}
	if n := st.Items[StateStage{StateDone, StageDispatch}]; n != 1 {
		t.Errorf("done/dispatch = %d, want 1", n)
	}
	if st.OldestPending != 100 {
		t.Errorf("oldest pending = %d, want 100", st.OldestPending)
	}
	if st.Due != 2 {
		t.Errorf("due = %d, want 2", st.Due)
	}
}

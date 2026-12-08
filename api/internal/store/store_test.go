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
		if err := s.MarkSent(ctx, it.ID, f, ""); err != nil {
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

// pendingWithKey counts the pending items that share a duplicate key.
func pendingWithKey(t *testing.T, s *Store, key string) int {
	t.Helper()
	items, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, it := range items {
		if it.Key == key && it.State == StatePending {
			n++
		}
	}
	return n
}

func mustFail(t *testing.T, s *Store, it *Item, now int64) {
	t.Helper()
	it.State, it.FinishedAt = StateFailed, now
	mustSave(t, s, it, now)
}

// Regression: Create refuses a second pending item with the same key, but a
// relaunch used to make one, so both items sent every file to aria2.
func TestRelaunchNeverMakesASecondPendingItemWithTheSameKey(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	old := mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "btih:x"}, 1)
	mustFail(t, s, &old, 2)
	// Resubmitted while the old one is failed: accepted, as it should be.
	again := mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "btih:x"}, 3)

	err := s.Relaunch(ctx, old.ID, 4)
	if !errors.Is(err, ErrDuplicate) {
		t.Errorf("relaunch while item %d is pending with the same key: err = %v, want ErrDuplicate", again.ID, err)
	}
	if n := pendingWithKey(t, s, "btih:x"); n != 1 {
		t.Fatalf("%d pending items with the same key, want 1", n)
	}
	if got, _ := s.Get(ctx, old.ID); got.State != StateFailed {
		t.Errorf("refused relaunch changed the item: %+v", got)
	}
}

func TestRelaunchAllNeverMakesASecondPendingItemWithTheSameKey(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	// A failed item whose key is pending again (resubmitted).
	old := mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "btih:x"}, 1)
	mustFail(t, s, &old, 2)
	mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "btih:x"}, 3)

	// Two failed items with the same key and none pending: one may resume.
	a := mustCreate(t, s, Item{Kind: "link", Source: "l", Key: "link:l"}, 1)
	mustFail(t, s, &a, 2)
	b := mustCreate(t, s, Item{Kind: "link", Source: "l", Key: "link:l"}, 3)
	mustFail(t, s, &b, 4)

	// An ordinary failed item.
	c := mustCreate(t, s, Item{Kind: "link", Source: "c", Key: "link:c"}, 1)
	mustFail(t, s, &c, 2)

	n, err := s.RelaunchAll(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int{"btih:x": 1, "link:l": 1, "link:c": 1} {
		if got := pendingWithKey(t, s, key); got != want {
			t.Errorf("key %s: %d pending items, want %d", key, got, want)
		}
	}
	if n != 2 {
		t.Errorf("relaunched %d, want 2 (one of link:l, and link:c)", n)
	}
}

// A database that already holds two pending items with the same key (made by
// the old relaunch) must upgrade: the oldest stays pending, the other fails.
func TestUpgradeResolvesDuplicatePendingItems(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v2.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, migrations[0]+`;`+migrations[1]+`;
		insert into items (kind, source, key, next_attempt_at, created_at, updated_at) values
			('magnet', 'm', 'btih:x', 1, 1, 1),
			('magnet', 'm', 'btih:x', 2, 2, 2),
			('link', 'l', 'link:l', 3, 3, 3);
		pragma user_version = 2;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for id, want := range map[int64]State{1: StatePending, 2: StateFailed, 3: StatePending} {
		got, err := s.Get(ctx, id)
		if err != nil || got.State != want {
			t.Errorf("item %d after upgrade: %+v %v, want %s", id, got, err, want)
		}
	}
	if got, _ := s.Get(ctx, 2); got.LastError == "" || got.FinishedAt == 0 {
		t.Errorf("failed duplicate needs a reason and an end time for the cleaner: %+v", got)
	}
	// The database itself now refuses a second pending item with a key.
	if _, err := s.db.ExecContext(ctx, `update items set state = 'pending' where id = 2`); err == nil {
		t.Error("unique index missing: a second pending item with the same key was accepted")
	}
}

// mustFinish takes an item through AllDebrid and aria2 the way the engine
// does: a magnet ID, a delayed file, one file sent, then done.
func mustFinish(t *testing.T, s *Store, it *Item, now int64) {
	t.Helper()
	ctx := context.Background()
	it.Stage, it.MagnetID, it.DelayedID = StageDispatch, 42, "d"
	it.ADStatus, it.ADStatusCode, it.Progress, it.FilesTotal = "Ready", 4, 100, 2
	if err := s.MarkSent(ctx, it.ID, "a", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDelay(ctx, it.ID, "b", "d1"); err != nil {
		t.Fatal(err)
	}
	it.State, it.Attempts, it.LastError, it.FinishedAt = StateDone, 2, "old", now
	mustSave(t, s, it, now)
}

func TestResend(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		kind     string
		stage    Stage
		magnetID int64
	}{
		{"magnet", StageSubmit, 0}, // uploaded again: AllDebrid may have dropped it
		{"link", StageSubmit, 0},   // unlocked again: the old link has expired
		{"torrent", StageWait, 42}, // the .torrent file is gone: reuse the magnet
	} {
		t.Run(tc.kind, func(t *testing.T) {
			s := open(t)
			it := mustCreate(t, s, Item{Kind: tc.kind, Source: "s", Key: "k"}, 1)
			if err := s.Resend(ctx, it.ID, 5); !errors.Is(err, ErrConflict) {
				t.Fatalf("resend pending: %v", err)
			}
			mustFinish(t, s, &it, 10)

			if err := s.Resend(ctx, it.ID, 20); err != nil {
				t.Fatal(err)
			}
			got, _ := s.Get(ctx, it.ID)
			if got.State != StatePending || got.Stage != tc.stage || got.MagnetID != tc.magnetID || got.DelayedID != "" ||
				got.Attempts != 0 || got.LastError != "" || got.ADStatus != "" || got.Progress != 0 ||
				got.NextAttemptAt != 20 || got.FinishedAt != 0 || got.PendingSince != 20 || got.FilesSent != 0 {
				t.Fatalf("after resend: %+v", got)
			}
			if sent, _ := s.SentFiles(ctx, it.ID); len(sent) != 0 {
				t.Errorf("sent files kept: %v", sent)
			}
			if d, _ := s.Delays(ctx, it.ID); len(d) != 0 {
				t.Errorf("delays kept: %v", d)
			}
		})
	}
}

func TestResendRefusals(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if err := s.Resend(ctx, 999, 5); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resend unknown: %v", err)
	}
	failed := mustCreate(t, s, Item{Kind: "link", Source: "f", Key: "f"}, 1)
	mustFail(t, s, &failed, 2)
	if err := s.Resend(ctx, failed.ID, 5); !errors.Is(err, ErrConflict) {
		t.Fatalf("resend failed item: %v", err)
	}

	old := mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "btih:x"}, 1)
	mustFinish(t, s, &old, 2)
	mustCreate(t, s, Item{Kind: "magnet", Source: "m", Key: "btih:x"}, 3)
	if err := s.Resend(ctx, old.ID, 4); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("resend while the key is pending: %v", err)
	}
	if n := pendingWithKey(t, s, "btih:x"); n != 1 {
		t.Fatalf("%d pending items with the same key, want 1", n)
	}
	got, _ := s.Get(ctx, old.ID)
	if got.State != StateDone || got.FilesSent != 1 {
		t.Errorf("refused resend changed the item: %+v", got)
	}
}

func TestGIDs(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	a := Item{Kind: "magnet", Source: "a", Key: "a"}
	b := Item{Kind: "magnet", Source: "b", Key: "b"}
	for _, it := range []*Item{&a, &b} {
		if err := s.Create(ctx, it, 1); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []struct {
		id        int64
		file, gid string
	}{{a.ID, "f2", "g2"}, {a.ID, "f1", "g1"}, {b.ID, "f", ""}} {
		if err := s.MarkSent(ctx, m.id, m.file, m.gid); err != nil {
			t.Fatal(err)
		}
	}
	gids, err := s.GIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if g := gids[a.ID]; len(g) != 2 || g[0] != "g1" || g[1] != "g2" {
		t.Fatalf("gids of a = %v", g)
	}
	if _, ok := gids[b.ID]; ok {
		t.Fatalf("file sent without a GID listed: %v", gids)
	}
	if it, _ := s.Get(ctx, a.ID); it.FilesSent != 2 {
		t.Fatalf("files sent = %d", it.FilesSent)
	}
}

// Files sent before GIDs were recorded upgrade with none.
func TestUpgradeFromVersion3(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v3.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, migrations[0]+";"+migrations[1]+";"+migrations[2]+`;
		insert into items (kind, source, key, state, next_attempt_at, created_at, updated_at) values ('link', 'l', 'k', 'done', 7, 7, 7);
		insert into sent_files (item_id, file) values (1, 'l');
		pragma user_version = 3;`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	gids, err := s.GIDs(ctx)
	if err != nil || len(gids) != 0 {
		t.Fatalf("gids = %v, err = %v", gids, err)
	}
	if it, err := s.Get(ctx, 1); err != nil || it.FilesSent != 1 {
		t.Fatalf("item = %+v, err = %v", it, err)
	}
}

// Package store persists items in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound  = errors.New("item not found")
	ErrConflict  = errors.New("item is not in a state that allows this")
	ErrDuplicate = errors.New("already queued")
)

type State string

const (
	StatePending State = "pending" // being processed or waiting for AllDebrid
	StateDone    State = "done"    // every file sent to aria2
	StateFailed  State = "failed"  // retries exhausted; waits for a manual relaunch
)

type Stage string

const (
	StageSubmit   Stage = "submit"   // not yet accepted by AllDebrid
	StageWait     Stage = "wait"     // accepted, waiting until the files are ready
	StageDispatch Stage = "dispatch" // ready, sending files to aria2
)

type Item struct {
	ID       int64  `json:"id"`
	Kind     string `json:"kind"`
	Source   string `json:"source"`
	Name     string `json:"name"`
	Key      string `json:"-"`
	Torrent  []byte `json:"-"`
	MagnetID int64  `json:"-"`
	// DelayedID is set for hoster links AllDebrid prepares asynchronously.
	DelayedID string `json:"-"`

	State     State  `json:"state"`
	Stage     Stage  `json:"stage"`
	Attempts  int    `json:"attempts"`
	LastError string `json:"lastError"`

	// Cached AllDebrid progress, so the UI never waits on AllDebrid.
	ADStatus     string  `json:"adStatus"`
	ADStatusCode int     `json:"adStatusCode"`
	Progress     float64 `json:"progress"`
	Size         int64   `json:"size"`

	FilesTotal int `json:"filesTotal"`
	FilesSent  int `json:"filesSent"`

	NextAttemptAt int64 `json:"nextAttemptAt"`
	CreatedAt     int64 `json:"createdAt"`
	UpdatedAt     int64 `json:"updatedAt"`
	FinishedAt    int64 `json:"finishedAt"`
	// PendingSince is when the item last became pending (created or
	// relaunched); the pending timeout counts from here.
	PendingSince int64 `json:"-"`
}

type Store struct{ db *sql.DB }

var migrations = []string{
	`create table items (
		id              integer primary key autoincrement,
		kind            text    not null,
		source          text    not null,
		name            text    not null default '',
		key             text    not null,
		torrent         blob,
		magnet_id       integer not null default 0,
		delayed_id      text    not null default '',
		state           text    not null default 'pending',
		stage           text    not null default 'submit',
		attempts        integer not null default 0,
		last_error      text    not null default '',
		ad_status       text    not null default '',
		ad_status_code  integer not null default 0,
		progress        real    not null default 0,
		size            integer not null default 0,
		files_total     integer not null default 0,
		next_attempt_at integer not null,
		created_at      integer not null,
		updated_at      integer not null,
		finished_at     integer not null default 0
	);
	create index items_state_next on items (state, next_attempt_at);
	create index items_key on items (key);
	create table sent_files (
		item_id integer not null references items(id) on delete cascade,
		file    text    not null,
		primary key (item_id, file)
	);`,
	// 2: the pending timeout counts from the last (re)launch, not creation;
	// delayed file links are tracked instead of waited for inline.
	`alter table items add column pending_since integer not null default 0;
	update items set pending_since = created_at;
	create table file_delays (
		item_id    integer not null references items(id) on delete cascade,
		file       text    not null,
		delayed_id text    not null,
		primary key (item_id, file)
	);`,
	// 3: at most one pending item per key. A relaunch used to make a second
	// one, and both sent every file to aria2. Duplicates already there keep
	// their oldest item; the others are failed, so the user can delete them.
	`update items set state = 'failed', last_error = 'already queued as another item',
		finished_at = cast(strftime('%s', 'now') as integer), updated_at = cast(strftime('%s', 'now') as integer)
	where state = 'pending' and id > (select min(p.id) from items p where p.key = items.key and p.state = 'pending');
	create unique index items_pending_key on items (key) where state = 'pending';`,
	// 4: the aria2 GID of each file sent, so the UI can show its download.
	// Files sent before this version have none.
	`alter table sent_files add column gid text not null default '';`,
}

func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate(ctx context.Context) error {
	var v int
	if err := s.db.QueryRowContext(ctx, `pragma user_version`).Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		if err := s.apply(ctx, i); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	return nil
}

func (s *Store) apply(ctx context.Context, i int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
		return err
	}
	// PRAGMA does not accept bound parameters; i is a loop index, not input.
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`pragma user_version = %d`, i+1)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Close() error                   { return s.db.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

const cols = `id, kind, source, name, key, magnet_id, delayed_id, state, stage, attempts, last_error,
	ad_status, ad_status_code, progress, size, files_total,
	(select count(*) from sent_files where item_id = items.id),
	next_attempt_at, created_at, updated_at, finished_at, pending_since`

type scanner interface{ Scan(dest ...any) error }

func scan(r scanner, extra ...any) (Item, error) {
	var it Item
	dest := []any{&it.ID, &it.Kind, &it.Source, &it.Name, &it.Key, &it.MagnetID, &it.DelayedID, &it.State, &it.Stage,
		&it.Attempts, &it.LastError, &it.ADStatus, &it.ADStatusCode, &it.Progress, &it.Size, &it.FilesTotal,
		&it.FilesSent, &it.NextAttemptAt, &it.CreatedAt, &it.UpdatedAt, &it.FinishedAt, &it.PendingSince}
	if len(extra) > 0 {
		dest = append(dest, &it.Torrent)
	}
	err := r.Scan(dest...)
	return it, err
}

// Create inserts an item. If an item with the same key is still pending it
// returns that item's ID and ErrDuplicate.
func (s *Store) Create(ctx context.Context, it *Item, now int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var existing int64
	err = tx.QueryRowContext(ctx, `select id from items where key = ? and state = 'pending' limit 1`, it.Key).Scan(&existing)
	if err == nil {
		it.ID = existing
		return ErrDuplicate
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	res, err := tx.ExecContext(ctx, `insert into items
		(kind, source, name, key, torrent, state, stage, next_attempt_at, created_at, updated_at, pending_since)
		values (?, ?, ?, ?, ?, 'pending', 'submit', ?, ?, ?, ?)`,
		it.Kind, it.Source, it.Name, it.Key, it.Torrent, now, now, now, now)
	if err != nil {
		return err
	}
	if it.ID, err = res.LastInsertId(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	it.State, it.Stage = StatePending, StageSubmit
	it.NextAttemptAt, it.CreatedAt, it.UpdatedAt, it.PendingSince = now, now, now, now
	return nil
}

// List returns every item, newest first. Torrent contents are not loaded.
func (s *Store) List(ctx context.Context) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, `select `+cols+` from items order by id desc`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		it, err := scan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

func (s *Store) Get(ctx context.Context, id int64) (Item, error) {
	it, err := scan(s.db.QueryRowContext(ctx, `select `+cols+` from items where id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return it, ErrNotFound
	}
	return it, err
}

// Due returns pending items whose next attempt is due, oldest first, with
// their torrent contents.
func (s *Store) Due(ctx context.Context, now int64) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx, `select `+cols+`, torrent from items
		where state = 'pending' and next_attempt_at <= ? order by id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []Item
	for rows.Next() {
		it, err := scan(rows, true)
		if err != nil {
			return nil, err
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// Save writes the mutable fields of a pending item. It returns ErrNotFound
// if the item was deleted, or is no longer pending (e.g. the cleaner failed
// it) in the meantime, so a worker never overwrites such a change.
func (s *Store) Save(ctx context.Context, it *Item, now int64) error {
	res, err := s.db.ExecContext(ctx, `update items set
		name = ?, torrent = ?, magnet_id = ?, delayed_id = ?, state = ?, stage = ?, attempts = ?, last_error = ?,
		ad_status = ?, ad_status_code = ?, progress = ?, size = ?, files_total = ?,
		next_attempt_at = ?, finished_at = ?, updated_at = ? where id = ? and state = 'pending'`,
		it.Name, it.Torrent, it.MagnetID, it.DelayedID, it.State, it.Stage, it.Attempts, it.LastError,
		it.ADStatus, it.ADStatusCode, it.Progress, it.Size, it.FilesTotal,
		it.NextAttemptAt, it.FinishedAt, now, it.ID)
	return affected(res, err)
}

// relaunch makes failed items pending again, never one whose key is already
// pending: that item would send every file to aria2 a second time.
const relaunch = `update items set state = 'pending', attempts = 0, last_error = '',
	next_attempt_at = ?, finished_at = 0, updated_at = ?, pending_since = ?
	where state = 'failed'
	and not exists (select 1 from items p where p.key = items.key and p.state = 'pending')`

// Relaunch makes a failed item pending again with a fresh retry budget and
// a fresh pending timeout. It returns ErrDuplicate if another item with the
// same key is pending, ErrConflict if the item has not failed.
func (s *Store) Relaunch(ctx context.Context, id, now int64) error {
	res, err := s.db.ExecContext(ctx, relaunch+` and id = ?`, now, now, now, id)
	if err := affected(res, err); !errors.Is(err, ErrNotFound) {
		return err
	}
	it, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if it.State == StateFailed {
		return ErrDuplicate // the only reason a failed item is not relaunched
	}
	return ErrConflict
}

// Resend makes a done item pending again, so its files reach aria2 a second
// time with fresh links: the old ones have expired. Magnets and hoster links
// go back to AllDebrid from the start; a torrent item waits on its existing
// AllDebrid magnet, as its .torrent file was dropped after the upload. It
// returns ErrDuplicate if another item with the same key is pending,
// ErrConflict if the item is not done.
func (s *Store) Resend(ctx context.Context, id, now int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `update items set state = 'pending',
		stage = case when kind = 'torrent' then 'wait' else 'submit' end,
		magnet_id = case when kind = 'torrent' then magnet_id else 0 end,
		delayed_id = '', attempts = 0, last_error = '', ad_status = '', ad_status_code = 0, progress = 0,
		next_attempt_at = ?, finished_at = 0, updated_at = ?, pending_since = ?
		where id = ? and state = 'done'
		and not exists (select 1 from items p where p.key = items.key and p.state = 'pending')`, now, now, now, id)
	if err := affected(res, err); errors.Is(err, ErrNotFound) {
		var state State
		switch err := tx.QueryRowContext(ctx, `select state from items where id = ?`, id).Scan(&state); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case state == StateDone:
			return ErrDuplicate // the only reason a done item is not resent
		}
		return ErrConflict
	} else if err != nil {
		return err
	}
	// Forget what was sent, or every file would be skipped as already sent.
	for _, q := range []string{`delete from sent_files where item_id = ?`, `delete from file_delays where item_id = ?`} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RelaunchAll relaunches every failed item and returns how many there were.
// It skips items whose key is already pending, and of several failed items
// with the same key relaunches only the newest.
func (s *Store) RelaunchAll(ctx context.Context, now int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, relaunch+`
		and id = (select max(f.id) from items f where f.key = items.key and f.state = 'failed')`, now, now, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) Delete(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `delete from items where id = ?`, id)
	return affected(res, err)
}

// SentFiles returns the files of an item already sent to aria2.
func (s *Store) SentFiles(ctx context.Context, id int64) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `select file from sent_files where item_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sent := map[string]bool{}
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		sent[f] = true
	}
	return sent, rows.Err()
}

// MarkSent records that a file was handed to aria2 as download gid and
// forgets any delay.
func (s *Store) MarkSent(ctx context.Context, id int64, file, gid string) error {
	if _, err := s.db.ExecContext(ctx, `insert into sent_files (item_id, file, gid) values (?, ?, ?)
		on conflict(item_id, file) do update set gid = excluded.gid`, id, file, gid); err != nil {
		return err
	}
	return s.ClearDelay(ctx, id, file)
}

// GIDs returns the aria2 GIDs of the files sent for each item, by item ID.
// Items without any are left out.
func (s *Store) GIDs(ctx context.Context) (map[int64][]string, error) {
	rows, err := s.db.QueryContext(ctx, `select item_id, gid from sent_files where gid != '' order by item_id, file`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var gid string
		if err := rows.Scan(&id, &gid); err != nil {
			return nil, err
		}
		out[id] = append(out[id], gid)
	}
	return out, rows.Err()
}

// Delays returns the AllDebrid delayed-link IDs of an item's files.
func (s *Store) Delays(ctx context.Context, id int64) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `select file, delayed_id from file_delays where item_id = ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	delays := map[string]string{}
	for rows.Next() {
		var f, d string
		if err := rows.Scan(&f, &d); err != nil {
			return nil, err
		}
		delays[f] = d
	}
	return delays, rows.Err()
}

func (s *Store) SetDelay(ctx context.Context, id int64, file, delayedID string) error {
	_, err := s.db.ExecContext(ctx, `insert into file_delays (item_id, file, delayed_id) values (?, ?, ?)
		on conflict(item_id, file) do update set delayed_id = excluded.delayed_id`, id, file, delayedID)
	return err
}

func (s *Store) ClearDelay(ctx context.Context, id int64, file string) error {
	_, err := s.db.ExecContext(ctx, `delete from file_delays where item_id = ? and file = ?`, id, file)
	return err
}

// Reap fails items pending since before pendingBefore, then deletes finished
// and failed items that ended before retainBefore. Both are unix seconds.
func (s *Store) Reap(ctx context.Context, now, pendingBefore, retainBefore int64) (expired, deleted int64, err error) {
	res, err := s.db.ExecContext(ctx, `update items set state = 'failed', finished_at = ?, updated_at = ?,
		last_error = 'timed out waiting for AllDebrid' where state = 'pending' and pending_since < ?`, now, now, pendingBefore)
	if err != nil {
		return 0, 0, err
	}
	expired, _ = res.RowsAffected()
	res, err = s.db.ExecContext(ctx, `delete from items where state in ('done', 'failed') and finished_at > 0 and finished_at < ?`, retainBefore)
	if err != nil {
		return expired, 0, err
	}
	deleted, _ = res.RowsAffected()
	return expired, deleted, nil
}

// StateStage is a state and stage pair, a key of Stats.Items.
type StateStage struct {
	State State
	Stage Stage
}

// Stats summarises the queue for monitoring.
type Stats struct {
	Items         map[StateStage]int
	OldestPending int64 // pending_since of the oldest pending item, 0 if none
	Due           int   // pending items whose next attempt is due at now
}

// Stats counts the items by state and stage.
func (s *Store) Stats(ctx context.Context, now int64) (Stats, error) {
	st := Stats{Items: map[StateStage]int{}}
	rows, err := s.db.QueryContext(ctx, `select state, stage, count(*) from items group by state, stage`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var k StateStage
		var n int
		if err := rows.Scan(&k.State, &k.Stage, &n); err != nil {
			return st, err
		}
		st.Items[k] = n
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	err = s.db.QueryRowContext(ctx, `select coalesce(min(pending_since), 0),
		count(case when next_attempt_at <= ? then 1 end) from items where state = 'pending'`, now).
		Scan(&st.OldestPending, &st.Due)
	return st, err
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

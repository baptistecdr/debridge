package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"

	"github.com/baptistecdr/debridge/internal/aria2"
	"github.com/baptistecdr/debridge/internal/store"
)

// fakeAD is a scriptable AllDebrid. Tests set its fields between ticks;
// the engine's workers call it concurrently, hence the lock.
type fakeAD struct {
	mu sync.Mutex

	upload     func(src string) alldebrid.UploadedMagnet
	uploadErr  error
	magnets    map[int64]alldebrid.Magnet
	magnetsErr error
	files      map[int64][]alldebrid.FileNode
	unlock     func(link string) alldebrid.UnlockData
	delayed    map[string]*alldebrid.DelayedData

	uploads      []string
	torrentNames []string
	torrentData  []string
	magnetCalls  int
	unlocks      []string
	restarts     []int64
}

func (f *fakeAD) set(fn func(*fakeAD)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeAD) read(fn func(*fakeAD)) { f.set(fn) }

func (f *fakeAD) UploadMagnets(_ context.Context, m ...string) ([]alldebrid.UploadedMagnet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, m...)
	if f.uploadErr != nil {
		return nil, f.uploadErr
	}
	return []alldebrid.UploadedMagnet{f.upload(m[0])}, nil
}

func (f *fakeAD) UploadTorrentFiles(_ context.Context, files ...alldebrid.TorrentFile) ([]alldebrid.UploadedMagnet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, files[0].Name)
	if f.uploadErr != nil {
		return nil, f.uploadErr
	}
	b, _ := io.ReadAll(files[0].Content)
	f.torrentNames = append(f.torrentNames, files[0].Name)
	f.torrentData = append(f.torrentData, string(b))
	return []alldebrid.UploadedMagnet{f.upload(files[0].Name)}, nil
}

func (f *fakeAD) Magnets(context.Context) ([]alldebrid.Magnet, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.magnetCalls++
	if f.magnetsErr != nil {
		return nil, f.magnetsErr
	}
	out := make([]alldebrid.Magnet, 0, len(f.magnets))
	for id := range f.magnets {
		out = append(out, f.magnets[id])
	}
	return out, nil
}

func (f *fakeAD) MagnetFiles(_ context.Context, ids ...int64) ([]alldebrid.MagnetFiles, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []alldebrid.MagnetFiles{{Files: f.files[ids[0]]}}, nil
}

func (f *fakeAD) RestartMagnet(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarts = append(f.restarts, id)
	return nil
}

func (f *fakeAD) Unlock(_ context.Context, link, _ string) (*alldebrid.UnlockData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unlocks = append(f.unlocks, link)
	if f.unlock != nil {
		u := f.unlock(link)
		return &u, nil
	}
	return &alldebrid.UnlockData{Link: "direct:" + link}, nil
}

func (f *fakeAD) DelayedLink(_ context.Context, id string) (*alldebrid.DelayedData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.delayed[id], nil
}

type dlCall struct {
	uri  string
	opts map[string]string
}

type fakeDL struct {
	mu     sync.Mutex
	calls  []dlCall
	failOn map[string]error         // one-shot failures by URI
	down   error                    // fails every call while set
	block  map[string]chan struct{} // calls for this URI wait until closed
	added  func(uri string)         // called after a successful call
	// What Active, Waiting and Stopped answer; RemoveResult deletes from stopped.
	active, waiting, stopped []aria2.Download
	removeErr                error
}

func (d *fakeDL) list(l *[]aria2.Download) ([]aria2.Download, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return nil, d.down
	}
	return append([]aria2.Download(nil), *l...), nil
}

func (d *fakeDL) Active(context.Context) ([]aria2.Download, error) { return d.list(&d.active) }
func (d *fakeDL) Waiting(context.Context, int) ([]aria2.Download, error) {
	return d.list(&d.waiting)
}
func (d *fakeDL) Stopped(context.Context, int) ([]aria2.Download, error) {
	return d.list(&d.stopped)
}

func (d *fakeDL) RemoveResult(_ context.Context, gid string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.removeErr != nil {
		return d.removeErr
	}
	for i := range d.stopped {
		if d.stopped[i].GID == gid {
			d.stopped = append(d.stopped[:i], d.stopped[i+1:]...)
			return nil
		}
	}
	return errors.New("not found")
}

func (d *fakeDL) AddURI(_ context.Context, uri string, opts map[string]string) (string, error) {
	d.mu.Lock()
	gate := d.block[uri]
	d.mu.Unlock()
	if gate != nil {
		<-gate
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return "", d.down
	}
	if err := d.failOn[uri]; err != nil {
		delete(d.failOn, uri)
		return "", err
	}
	d.calls = append(d.calls, dlCall{uri, opts})
	if d.added != nil {
		d.added(uri)
	}
	return "gid" + strconv.Itoa(len(d.calls)), nil
}

func (d *fakeDL) uris() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.calls))
	for _, c := range d.calls {
		out = append(out, c.uri)
	}
	return out
}

func (d *fakeDL) call(i int) dlCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[i]
}

type env struct {
	t     *testing.T
	store *store.Store
	ad    *fakeAD
	dl    *fakeDL
	eng   *Engine
	clock time.Time
}

func newEnv(t *testing.T, workers ...int) *env {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	e := &env{
		t: t, store: s,
		ad:    &fakeAD{magnets: map[int64]alldebrid.Magnet{}, files: map[int64][]alldebrid.FileNode{}, delayed: map[string]*alldebrid.DelayedData{}},
		dl:    &fakeDL{failOn: map[string]error{}, block: map[string]chan struct{}{}},
		clock: time.Unix(1_000_000, 0),
	}
	n := 1
	if len(workers) > 0 {
		n = workers[0]
	}
	e.eng = New(s, e.ad, e.dl, &Settings{
		PollInterval: 30 * time.Second, RetryBaseDelay: 10 * time.Second, MaxRetries: 3, Workers: n,
		DownloadDir: "/dl", Exclude: []string{"*.nfo"},
		RetentionDays: 7, PendingTimeout: 72 * time.Hour, CleanupInterval: time.Hour,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var clockMu sync.Mutex
	e.eng.now = func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return e.clock }
	return e
}

func (e *env) add(kind, source, key string, torrent []byte) store.Item {
	e.t.Helper()
	it := store.Item{Kind: kind, Source: source, Name: source, Key: key, Torrent: torrent}
	if err := e.store.Create(context.Background(), &it, e.clock.Unix()); err != nil {
		e.t.Fatal(err)
	}
	return it
}

func (e *env) get(id int64) store.Item {
	e.t.Helper()
	it, err := e.store.Get(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return it
}

// tick advances the clock, runs one tick and waits for its workers.
func (e *env) tick(advance time.Duration) {
	e.clock = e.clock.Add(advance)
	e.eng.Tick(context.Background())
	e.eng.Drain()
}

func ready(name string) func(string) alldebrid.UploadedMagnet {
	return func(string) alldebrid.UploadedMagnet {
		return alldebrid.UploadedMagnet{ID: 7, Name: name, Ready: true}
	}
}

func notReady(id int64, name string) func(string) alldebrid.UploadedMagnet {
	return func(string) alldebrid.UploadedMagnet {
		return alldebrid.UploadedMagnet{ID: id, Name: name}
	}
}

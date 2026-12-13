// Package engine moves items through AllDebrid to aria2.
//
// Every item is a small state machine persisted after each step:
//
//	submit   ask AllDebrid to fetch the magnet/torrent (or unlock the link)
//	wait     poll until AllDebrid has the files ready
//	dispatch unlock each file and hand it to aria2
//
// An item that AllDebrid already has (a cached magnet) skips "wait". Items
// are processed by a small pool of workers, and nothing blocks a worker for
// long: links AllDebrid prepares asynchronously are polled like any other
// state.
//
// Errors are of two kinds (see outage.go). An error that concerns the item
// is retried with exponential backoff; once an item has failed MaxRetries
// times in a stage it is parked as "failed" until the user relaunches it. An
// error that concerns every item (AllDebrid or aria2 down, bad API key, rate
// limit) pauses the whole engine instead and costs no item an attempt.
//
// Separately, downloads aria2 abandoned because AllDebrid answered HTTP 429
// are added to aria2 again (see requeue.go), and aria2's downloads are read
// for the UI while someone looks at it (see downloads.go).
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"

	"github.com/baptistecdr/debridge/internal/aria2"
	"github.com/baptistecdr/debridge/internal/metrics"
	"github.com/baptistecdr/debridge/internal/store"
)

// Debrid is the part of the AllDebrid SDK the engine uses.
type Debrid interface {
	UploadMagnets(ctx context.Context, magnets ...string) ([]alldebrid.UploadedMagnet, error)
	UploadTorrentFiles(ctx context.Context, files ...alldebrid.TorrentFile) ([]alldebrid.UploadedMagnet, error)
	Magnets(ctx context.Context) ([]alldebrid.Magnet, error)
	MagnetFiles(ctx context.Context, ids ...int64) ([]alldebrid.MagnetFiles, error)
	RestartMagnet(ctx context.Context, id int64) error
	Unlock(ctx context.Context, link, password string) (*alldebrid.UnlockData, error)
	DelayedLink(ctx context.Context, id string) (*alldebrid.DelayedData, error)
}

// Downloader queues direct links in aria2.
type Downloader interface {
	AddURI(ctx context.Context, uri string, opts map[string]string) (string, error)
	Active(ctx context.Context) ([]aria2.Download, error)
	Waiting(ctx context.Context, num int) ([]aria2.Download, error)
	Stopped(ctx context.Context, num int) ([]aria2.Download, error)
	RemoveResult(ctx context.Context, gid string) error
}

type Settings struct {
	PollInterval    time.Duration
	RetryBaseDelay  time.Duration
	MaxRetries      int
	Workers         int
	DownloadDir     string
	Exclude         []string // glob patterns matched against file names
	RetentionDays   int
	PendingTimeout  time.Duration
	CleanupInterval time.Duration
	Metrics         *metrics.Metrics // nil: a private, unexported set
}

type Engine struct {
	store *store.Store
	ad    Debrid
	dl    Downloader
	cfg   Settings
	log   *slog.Logger
	m     *metrics.Metrics
	now   func() time.Time
	wake  chan struct{}

	slots    chan struct{} // one token per worker
	workers  sync.WaitGroup
	mu       sync.Mutex
	inFlight map[int64]bool
	outage   outage
	requeue  map[string]*requeueState // by aria2 GID; used by Run's goroutine only
	dls      downloadSnapshot         // aria2's downloads, for the UI
}

const (
	maxBackoff   = time.Hour
	tickInterval = 5 * time.Second
)

func New(s *store.Store, ad Debrid, dl Downloader, cfg *Settings, log *slog.Logger) *Engine {
	c := *cfg
	if c.Workers < 1 {
		c.Workers = 1
	}
	m := c.Metrics
	if m == nil {
		m = metrics.New()
	}
	return &Engine{
		store: s, ad: instrumentedDebrid{ad, m}, dl: instrumentedDownloader{dl, m}, cfg: c, log: log, m: m, now: time.Now,
		wake:     make(chan struct{}, 1),
		slots:    make(chan struct{}, c.Workers),
		inFlight: map[int64]bool{},
		requeue:  map[string]*requeueState{},
	}
}

// Wake makes the engine look for due items now, e.g. right after a submission.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Run processes due items and cleans old ones until ctx is cancelled, then
// waits for the workers to stop.
func (e *Engine) Run(ctx context.Context) {
	tick := time.NewTicker(tickInterval)
	defer tick.Stop()
	clean := time.NewTicker(e.cfg.CleanupInterval)
	defer clean.Stop()
	requeue := time.NewTicker(e.cfg.PollInterval)
	defer requeue.Stop()
	defer e.Drain()
	e.Clean(ctx)
	e.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			e.RefreshDownloads(ctx)
		case <-e.wake:
		case <-clean.C:
			e.Clean(ctx)
			continue
		case <-requeue.C:
			e.Requeue(ctx)
			continue
		}
		e.Tick(ctx)
	}
}

// Busy returns how many workers are processing an item.
func (e *Engine) Busy() int { return len(e.slots) }

// Paused reports whether an outage pauses the engine.
func (e *Engine) Paused() bool {
	_, paused := e.pausedUntil()
	return paused
}

// Drain waits until no worker is running.
func (e *Engine) Drain() { e.workers.Wait() }

// Clean fails items stuck pending for too long and deletes old finished ones.
// Workers may be running: the store never lets them overwrite an item the
// cleaner has failed.
func (e *Engine) Clean(ctx context.Context) {
	now := e.now()
	expired, deleted, err := e.store.Reap(ctx, now.Unix(),
		now.Add(-e.cfg.PendingTimeout).Unix(),
		now.AddDate(0, 0, -e.cfg.RetentionDays).Unix())
	if err != nil {
		e.log.Error("cleanup", "err", err)
		return
	}
	e.m.ItemsExpired.Add(float64(expired))
	e.m.ItemsDeleted.WithLabelValues("retention").Add(float64(deleted))
	if expired > 0 || deleted > 0 {
		e.log.Info("cleanup", "expired", expired, "deleted", deleted)
	}
}

// Tick hands every due item that is not already being processed to a free
// worker. It does not wait for the workers; items left over when every
// worker is busy are picked up by a later tick.
func (e *Engine) Tick(ctx context.Context) {
	if until, paused := e.pausedUntil(); paused {
		e.log.Debug("paused by outage", "until", until)
		return
	}
	items, err := e.store.Due(ctx, e.now().Unix())
	if err != nil {
		e.log.Error("load due items", "err", err)
		return
	}
	st := &tickState{}
	for i := range items {
		it := items[i]
		if !e.claim(it.ID) {
			continue
		}
		select {
		case e.slots <- struct{}{}:
		default:
			e.release(it.ID)
			return // every worker is busy
		}
		e.workers.Go(func() {
			defer func() { <-e.slots; e.release(it.ID) }()
			e.process(ctx, &it, st)
		})
	}
}

func (e *Engine) claim(id int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.inFlight[id] {
		return false
	}
	e.inFlight[id] = true
	return true
}

func (e *Engine) release(id int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.inFlight, id)
}

// tickState shares one AllDebrid magnet listing between the workers of a tick.
type tickState struct {
	mu      sync.Mutex
	fetched bool
	magnets map[int64]alldebrid.Magnet
	err     error
}

func (e *Engine) magnetStatus(ctx context.Context, st *tickState, id int64) (alldebrid.Magnet, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if !st.fetched {
		st.fetched = true
		list, err := e.ad.Magnets(ctx)
		if err != nil {
			st.err = err
		} else {
			st.magnets = make(map[int64]alldebrid.Magnet, len(list))
			for i := range list {
				st.magnets[list[i].ID] = list[i]
			}
		}
	}
	if st.err != nil {
		return alldebrid.Magnet{}, st.err
	}
	m, ok := st.magnets[id]
	if !ok {
		return m, fmt.Errorf("magnet %d no longer exists at AllDebrid", id)
	}
	return m, nil
}

func (e *Engine) process(ctx context.Context, it *store.Item, st *tickState) {
	log := e.log.With("item", it.ID, "kind", it.Kind)
	for {
		stage := it.Stage
		var done, waiting bool
		var err error
		switch stage {
		case store.StageSubmit:
			done, err = e.submit(ctx, it)
		case store.StageWait:
			done, waiting, err = e.wait(ctx, it, st)
		case store.StageDispatch:
			done, waiting, err = e.dispatch(ctx, it)
		default:
			err = fmt.Errorf("unknown stage %q", stage)
		}
		if err != nil {
			if ctx.Err() == nil {
				e.fail(ctx, it, err, log)
			} // else shutting down: not the item's fault, leave it due
			return
		}
		// The step completed, maybe just as shutdown began: persist it anyway
		// (save ignores cancellation), or a restart would repeat it.
		now := e.now()
		e.healthy()
		switch {
		case done:
			it.State, it.Attempts, it.LastError, it.FinishedAt = store.StateDone, 0, "", now.Unix()
			if e.save(ctx, it, log) {
				e.m.ItemsCompleted.WithLabelValues(it.Kind).Inc()
				e.m.BytesCompleted.Add(float64(max(it.Size, 0)))
				if it.PendingSince > 0 {
					e.m.ItemDuration.WithLabelValues(it.Kind).Observe(float64(max(now.Unix()-it.PendingSince, 0)))
				}
			}
			log.Info("done", "name", it.Name)
			return
		case waiting:
			it.NextAttemptAt = now.Add(e.cfg.PollInterval).Unix()
			e.save(ctx, it, log)
			return
		}
		// The stage advanced: reset the retry budget and persist before
		// moving on, so progress (e.g. the AllDebrid magnet ID) is never lost.
		it.Attempts, it.LastError = 0, ""
		e.save(ctx, it, log)
		if ctx.Err() != nil || it.Stage == stage || it.Stage == store.StageWait {
			// Never loop without progress. After a fresh submit, also leave
			// the first status check to the next tick: the item is already
			// due, and AllDebrid needs a moment to list a new magnet.
			return
		}
	}
}

// save persists the item even during shutdown: it records work already done
// at AllDebrid or aria2. It reports whether the item was written: not when
// it was deleted, or failed by the cleaner, in the meantime.
func (e *Engine) save(ctx context.Context, it *store.Item, log *slog.Logger) bool {
	err := e.store.Save(context.WithoutCancel(ctx), it, e.now().Unix())
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		log.Error("save item", "err", err)
	}
	return err == nil
}

// fail records an error. An outage pauses the engine without costing the
// item an attempt; any other error schedules a retry or parks the item.
func (e *Engine) fail(ctx context.Context, it *store.Item, err error, log *slog.Logger) {
	now := e.now()
	it.LastError = err.Error()
	if isOutage(err) {
		it.NextAttemptAt = e.enterOutage(err).Unix()
		log.Warn("outage: pausing", "until", time.Unix(it.NextAttemptAt, 0), "err", err)
		e.save(ctx, it, log)
		return
	}
	e.healthy() // AllDebrid and aria2 answered; the problem is this item
	it.Attempts++
	e.m.ItemErrors.WithLabelValues(string(it.Stage)).Inc()
	if it.Attempts >= e.cfg.MaxRetries {
		it.State, it.FinishedAt = store.StateFailed, now.Unix()
		e.m.ItemsFailed.WithLabelValues(it.Kind, string(it.Stage)).Inc()
		log.Error("giving up", "attempts", it.Attempts, "err", err)
	} else {
		delay := backoff(e.cfg.RetryBaseDelay, it.Attempts)
		it.NextAttemptAt = now.Add(delay).Unix()
		log.Warn("will retry", "attempt", it.Attempts, "retryIn", delay, "err", err)
	}
	e.save(ctx, it, log)
}

func backoff(base time.Duration, attempts int) time.Duration {
	d := base
	for i := 1; i < attempts && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

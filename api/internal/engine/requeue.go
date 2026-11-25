package engine

import (
	"context"
	"strings"
	"time"

	"github.com/baptistecdr/debridge/internal/aria2"
)

// aria2 gives up on a download at once when the server answers HTTP 429,
// which AllDebrid does when too many downloads hit it. Requeue adds such
// downloads to aria2 again, with the same link, folder and file name, after
// a delay that doubles each time.
const (
	requeueBaseDelay = 30 * time.Second
	requeueMaxDelay  = 10 * time.Minute
	requeueMaxTries  = 10
	// aria2 keeps the last 1000 stopped downloads by default.
	stoppedLimit = 1000
)

type requeueState struct {
	tries   int       // times this download's link was already requeued
	seen    time.Time // when it was first seen failed; zero until then
	retired bool      // requeued, or given up on: ignore it
}

// Requeue re-adds the downloads aria2 dropped because of a rate limit. It
// is only ever called from one goroutine.
func (e *Engine) Requeue(ctx context.Context) {
	stopped, err := e.dl.Stopped(ctx, stoppedLimit)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Debug("list stopped aria2 downloads", "err", err)
		}
		return
	}
	now := e.now()
	for i := range stopped {
		d := &stopped[i]
		if !d.RateLimited() {
			delete(e.requeue, d.GID) // finished or removed: nothing more to do
			continue
		}
		st := e.requeue[d.GID]
		if st == nil {
			st = &requeueState{}
			e.requeue[d.GID] = st
		}
		if st.retired {
			continue
		}
		if st.seen.IsZero() {
			st.seen = now
		}
		uri, opts, ok := requeueRequest(d)
		if !ok {
			st.retired = true
			continue
		}
		if st.tries >= requeueMaxTries {
			st.retired = true
			e.log.Error("aria2 download still rate limited, giving up", "gid", d.GID, "file", opts["out"], "tries", st.tries)
			continue
		}
		if now.Sub(st.seen) < backoffCapped(requeueBaseDelay, st.tries+1, requeueMaxDelay) {
			continue
		}
		gid, err := e.dl.AddURI(ctx, uri, opts)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Warn("requeue aria2 download", "gid", d.GID, "err", err)
			}
			return // aria2 is likely down: try again on the next pass
		}
		e.m.Requeued.Inc()
		e.log.Info("requeued rate-limited aria2 download", "gid", d.GID, "newGid", gid, "file", opts["out"], "try", st.tries+1)
		e.requeue[gid] = &requeueState{tries: st.tries + 1}
		// Forget the failed one so it is not requeued twice. If aria2
		// refuses, remember it here instead.
		st.retired = true
		if err := e.dl.RemoveResult(context.WithoutCancel(ctx), d.GID); err != nil {
			e.log.Warn("remove requeued aria2 download", "gid", d.GID, "err", err)
		} else {
			delete(e.requeue, d.GID)
		}
	}
}

// requeueRequest rebuilds the addUri call of a single-file HTTP download.
func requeueRequest(d *aria2.Download) (uri string, opts map[string]string, ok bool) {
	if len(d.Files) != 1 || len(d.Files[0].URIs) == 0 || d.Files[0].URIs[0].URI == "" {
		return "", nil, false
	}
	opts = map[string]string{}
	if d.Dir != "" {
		opts["dir"] = d.Dir
	}
	if p := d.Files[0].Path; p != "" {
		out := p
		if d.Dir != "" {
			out = strings.TrimPrefix(p, strings.TrimRight(d.Dir, "/")+"/")
		}
		opts["out"] = out
	}
	return d.Files[0].URIs[0].URI, opts, true
}

func backoffCapped(base time.Duration, attempts int, limit time.Duration) time.Duration {
	return min(backoff(base, attempts), limit)
}

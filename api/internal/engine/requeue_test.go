package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/baptistecdr/debridge/internal/aria2"
)

func rateLimited(gid, uri, dir, out string) aria2.Download {
	return aria2.Download{
		GID: gid, Status: "error", ErrorCode: "22",
		ErrorMessage: "The response status is not successful. status=429",
		Dir:          dir,
		Files:        []aria2.File{{Path: dir + "/" + out, URIs: []aria2.URI{{URI: uri}}}},
	}
}

// requeue advances the clock and runs one requeue pass.
func (e *env) requeue(advance time.Duration) {
	e.clock = e.clock.Add(advance)
	e.eng.Requeue(context.Background())
}

func TestRequeueRateLimited(t *testing.T) {
	e := newEnv(t)
	e.dl.stopped = []aria2.Download{
		rateLimited("a", "https://cdn/a", "/dl/Show", "S01E01.mkv"),
		{GID: "b", Status: "complete"},
		{GID: "c", Status: "error", ErrorCode: "3", ErrorMessage: "status=404"},
	}

	e.requeue(0) // first seen: wait before retrying
	if n := len(e.dl.uris()); n != 0 {
		t.Fatalf("requeued at once: %d calls", n)
	}
	e.requeue(requeueBaseDelay)
	if got := e.dl.uris(); len(got) != 1 || got[0] != "https://cdn/a" {
		t.Fatalf("calls = %v", got)
	}
	if c := e.dl.call(0); c.opts["dir"] != "/dl/Show" || c.opts["out"] != "S01E01.mkv" {
		t.Fatalf("opts = %v", c.opts)
	}
	if len(e.dl.stopped) != 2 {
		t.Fatalf("failed download not removed: %v", e.dl.stopped)
	}
	if v := testutil.ToFloat64(e.eng.m.Requeued); v != 1 {
		t.Fatalf("requeued metric = %v", v)
	}
	e.requeue(time.Hour) // nothing rate limited left
	if n := len(e.dl.uris()); n != 1 {
		t.Fatalf("requeued twice: %d calls", n)
	}
}

func TestRequeueBacksOffAndGivesUp(t *testing.T) {
	e := newEnv(t)
	e.dl.stopped = []aria2.Download{rateLimited("g0", "https://cdn/f", "/dl", "f")}
	// Every requeued download fails again with 429 under the GID AddURI
	// returned (called with the fake's lock held).
	e.dl.added = func(uri string) {
		gid := fmt.Sprintf("gid%d", len(e.dl.calls))
		e.dl.stopped = append(e.dl.stopped, rateLimited(gid, uri, "/dl", "f"))
	}
	var waits []time.Duration
	for range 200 {
		before := len(e.dl.uris())
		e.requeue(0) // records when the new failure is first seen
		for wait := time.Duration(0); len(e.dl.uris()) == before && wait < time.Hour; wait += 10 * time.Second {
			e.requeue(10 * time.Second)
		}
		if len(e.dl.uris()) == before {
			break
		}
		waits = append(waits, e.clock.Sub(time.Unix(1_000_000, 0)))
	}
	if len(waits) != requeueMaxTries {
		t.Fatalf("requeued %d times, want %d", len(waits), requeueMaxTries)
	}
	gap := func(i int) time.Duration {
		if i == 0 {
			return waits[0]
		}
		return waits[i] - waits[i-1]
	}
	if gap(0) != 30*time.Second || gap(1) != time.Minute || gap(9) != requeueMaxDelay {
		t.Fatalf("delays = %v %v ... %v", gap(0), gap(1), gap(9))
	}
}

func TestRequeueRemoveFails(t *testing.T) {
	e := newEnv(t)
	e.dl.stopped = []aria2.Download{rateLimited("a", "https://cdn/a", "/dl", "a")}
	e.dl.removeErr = errors.New("nope")
	e.requeue(0)
	e.requeue(requeueBaseDelay)
	e.requeue(time.Hour)
	if n := len(e.dl.uris()); n != 1 {
		t.Fatalf("requeued %d times, want once", n)
	}
}

func TestRequeueAria2Down(t *testing.T) {
	e := newEnv(t)
	e.dl.stopped = []aria2.Download{rateLimited("a", "https://cdn/a", "/dl", "a")}
	e.requeue(0)
	e.dl.down = &aria2.UnavailableError{Err: errors.New("down")}
	e.requeue(requeueBaseDelay)
	e.dl.down = nil
	e.requeue(0)
	if n := len(e.dl.uris()); n != 1 {
		t.Fatalf("calls = %d, want 1 once aria2 is back", n)
	}
}

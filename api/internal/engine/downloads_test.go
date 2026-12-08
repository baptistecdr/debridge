package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/baptistecdr/debridge/internal/aria2"
)

// refresh marks the list as viewed, then reads aria2's downloads.
func (e *env) refresh() {
	e.eng.Downloads(nil)
	e.eng.RefreshDownloads(context.Background())
}

func TestDownloadsNotReadUnlessViewed(t *testing.T) {
	e := newEnv(t)
	e.dl.active = []aria2.Download{{GID: "a", Status: "active"}}
	e.eng.RefreshDownloads(context.Background())
	if d := e.eng.Downloads([]string{"a"}); d != nil {
		t.Fatalf("aria2 read while nobody looked: %+v", d)
	}
	e.eng.RefreshDownloads(context.Background()) // Downloads above was a view
	if d := e.eng.Downloads([]string{"a"}); d == nil || d.State != DownloadActive {
		t.Fatalf("aria2 not read while viewed: %+v", d)
	}
	e.clock = e.clock.Add(viewedWindow)
	e.dl.active = []aria2.Download{{GID: "a", Status: "complete"}}
	e.eng.RefreshDownloads(context.Background())
	if d := e.eng.Downloads([]string{"a"}); d.State != DownloadActive {
		t.Fatalf("aria2 read after the list was left: %+v", d)
	}
}

func TestDownloadsSummary(t *testing.T) {
	e := newEnv(t)
	e.dl.active = []aria2.Download{{GID: "a", Status: "active", TotalLength: 100, CompletedLength: 40, DownloadSpeed: 10}}
	e.dl.waiting = []aria2.Download{{GID: "w", Status: "waiting", TotalLength: 50}, {GID: "p", Status: "paused"}}
	e.dl.stopped = []aria2.Download{
		{GID: "c", Status: "complete", TotalLength: 30, CompletedLength: 30},
		{GID: "e", Status: "error", ErrorCode: "3", ErrorMessage: "status=404"},
		{GID: "e2", Status: "error", ErrorCode: "9"},
		{GID: "r", Status: "removed"},
	}
	if d := e.eng.Downloads([]string{"a"}); d != nil {
		t.Fatalf("state before aria2 answered = %+v", d)
	}
	e.refresh()

	for _, tc := range []struct {
		gids  []string
		state string
		err   string
	}{
		{[]string{"a", "w", "c"}, DownloadActive, ""},
		{[]string{"w", "c"}, DownloadQueued, ""},
		{[]string{"p", "c"}, DownloadPaused, ""},
		{[]string{"c", "gone"}, DownloadComplete, ""},
		{[]string{"a", "e"}, DownloadError, "status=404"},
		{[]string{"e2"}, DownloadError, "aria2 error 9"},
		{[]string{"r"}, DownloadError, removedError},
		{[]string{"gone"}, DownloadUnknown, ""},
	} {
		d := e.eng.Downloads(tc.gids)
		if d == nil || d.State != tc.state || d.Error != tc.err || d.Files != len(tc.gids) {
			t.Errorf("%v: %+v, want %s %q", tc.gids, d, tc.state, tc.err)
		}
	}
	d := e.eng.Downloads([]string{"a", "w", "c", "gone"})
	if d.TotalBytes != 180 || d.CompletedBytes != 70 || d.Speed != 10 || d.Missing != 1 ||
		d.Active != 1 || d.Queued != 1 || d.Complete != 1 {
		t.Fatalf("summary = %+v", d)
	}
}

func TestDownloadsUnknownWhileAria2Down(t *testing.T) {
	e := newEnv(t)
	e.dl.active = []aria2.Download{{GID: "a", Status: "active"}}
	e.refresh()
	e.dl.down = errors.New("connection refused")
	e.refresh()
	if d := e.eng.Downloads([]string{"a"}); d != nil {
		t.Fatalf("stale state while aria2 is down: %+v", d)
	}
}

// The GID aria2 gives each file is recorded with it.
func TestGIDsRecorded(t *testing.T) {
	e := newEnv(t)
	it := e.add("link", "https://host/f", "link:f", nil)
	e.tick(0)
	gids, err := e.store.GIDs(context.Background())
	if err != nil || len(gids[it.ID]) != 1 || gids[it.ID][0] != "gid1" {
		t.Fatalf("gids = %v, err = %v", gids, err)
	}
}

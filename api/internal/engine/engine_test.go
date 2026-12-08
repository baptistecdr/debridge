package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"

	"github.com/baptistecdr/debridge/internal/aria2"
	"github.com/baptistecdr/debridge/internal/store"
)

func tree() []alldebrid.FileNode {
	return []alldebrid.FileNode{
		{N: "Show", E: []alldebrid.FileNode{{N: "a.mkv", L: "L1"}, {N: "a.NFO", L: "L2"}}}, // excluded by "*.nfo", whatever the case
		{N: "b.mkv", L: "L3"},
	}
}

func TestCachedMagnetGoesStraightToAria2(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = ready("Cool")
	e.ad.files[7] = tree()
	it := e.add("magnet", "magnet:?xt=urn:btih:x", "k", nil)

	e.tick(0)

	got := e.get(it.ID)
	if got.State != store.StateDone || got.FilesTotal != 2 || got.FilesSent != 2 {
		t.Fatalf("item = %+v", got)
	}
	if want := []string{"direct:L1", "direct:L3"}; !reflect.DeepEqual(e.dl.uris(), want) {
		t.Fatalf("aria2 got %v, want %v (the .nfo must be excluded)", e.dl.uris(), want)
	}
	if d := e.dl.call(0).opts["dir"]; d != "/dl/Cool/Show" {
		t.Errorf("nested file dir = %q", d)
	}
	if d := e.dl.call(1).opts["dir"]; d != "/dl/Cool" {
		t.Errorf("root file dir = %q", d)
	}
	if e.ad.magnetCalls != 0 {
		t.Error("a cached magnet must not be polled")
	}
}

func TestResendSendsEveryFileAgain(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = ready("Cool")
	e.ad.files[7] = tree()
	mag := e.add("magnet", "magnet:?xt=urn:btih:x", "k", nil)
	tor := e.add("torrent", "linux.torrent", "t", []byte("d4:infod4:name1:aee"))
	e.tick(0)
	e.tick(time.Minute) // one worker: the torrent comes second
	if e.get(mag.ID).State != store.StateDone || e.get(tor.ID).State != store.StateDone || len(e.dl.uris()) != 4 {
		t.Fatalf("first run: %+v %+v, aria2 got %v", e.get(mag.ID), e.get(tor.ID), e.dl.uris())
	}

	ctx := context.Background()
	for _, id := range []int64{mag.ID, tor.ID} {
		if err := e.store.Resend(ctx, id, e.clock.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	// The torrent's file is gone: it reuses its magnet, which AllDebrid lists.
	e.ad.magnets[7] = alldebrid.Magnet{ID: 7, Status: "Ready", StatusCode: 4, Size: 100}
	e.tick(time.Minute)
	e.tick(time.Minute)

	for _, id := range []int64{mag.ID, tor.ID} {
		if got := e.get(id); got.State != store.StateDone || got.FilesSent != 2 {
			t.Fatalf("after resend: %+v", got)
		}
	}
	if len(e.ad.uploads) != 3 || len(e.ad.torrentNames) != 1 { // uploads counts the torrent too
		t.Errorf("uploads: %v, torrents: %v; want the magnet uploaded again, the torrent not", e.ad.uploads, e.ad.torrentNames)
	}
	if n := len(e.dl.uris()); n != 8 {
		t.Errorf("aria2 got %d downloads, want every file twice (8)", n)
	}
}

// Found against the real AllDebrid: a torrent whose tree is one folder named
// after the torrent must not end up as <dir>/Name/Name.
func TestSingleRootFolderIsNotWrappedTwice(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = ready("Sintel")
	e.ad.files[7] = []alldebrid.FileNode{{N: "Sintel", E: []alldebrid.FileNode{
		{N: "Sintel.mp4", L: "L1"},
		{N: "Subs", E: []alldebrid.FileNode{{N: "en.srt", L: "L2"}}},
	}}}
	e.add("magnet", "m", "k", nil)

	e.tick(0)
	if d := e.dl.call(0).opts["dir"]; d != "/dl/Sintel" {
		t.Errorf("root file dir = %q, want /dl/Sintel", d)
	}
	if d := e.dl.call(1).opts["dir"]; d != "/dl/Sintel/Subs" {
		t.Errorf("nested file dir = %q, want /dl/Sintel/Subs", d)
	}
}

func TestUncachedMagnetIsStoredAndPolledUntilReady(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = notReady(7, "Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "b.mkv", L: "L3"}}
	it := e.add("magnet", "magnet:?xt=urn:btih:x", "k", nil)

	e.tick(0)
	if got := e.get(it.ID); got.Stage != store.StageWait || got.State != store.StatePending || got.Attempts != 0 || len(e.dl.uris()) != 0 {
		t.Fatalf("after submit: %+v", got)
	}

	e.ad.magnets[7] = alldebrid.Magnet{ID: 7, Status: "Downloading", StatusCode: 1, Size: 100, Downloaded: 40}
	e.tick(31 * time.Second)
	got := e.get(it.ID)
	if got.State != store.StatePending || got.ADStatus != "Downloading" || got.Progress != 40 || len(e.dl.uris()) != 0 {
		t.Fatalf("while downloading: %+v", got)
	}

	calls := e.ad.magnetCalls
	e.tick(5 * time.Second) // before the next poll is due
	if e.ad.magnetCalls != calls {
		t.Error("item polled before its poll interval elapsed")
	}

	e.ad.magnets[7] = alldebrid.Magnet{ID: 7, Status: "Ready", StatusCode: 4, Size: 100}
	e.tick(31 * time.Second)
	if got := e.get(it.ID); got.State != store.StateDone || !reflect.DeepEqual(e.dl.uris(), []string{"direct:L3"}) {
		t.Fatalf("after ready: %+v, aria2 %v", got, e.dl.uris())
	}
}

func TestOneMagnetListCallServesAllWaitingItems(t *testing.T) {
	e := newEnv(t, 4)
	e.ad.upload = notReady(7, "A")
	e.add("magnet", "m1", "k1", nil)
	e.tick(0)
	e.ad.upload = notReady(8, "B")
	e.add("magnet", "m2", "k2", nil)
	e.tick(0)
	e.ad.magnets[7] = alldebrid.Magnet{ID: 7, StatusCode: 1}
	e.ad.magnets[8] = alldebrid.Magnet{ID: 8, StatusCode: 1}

	e.ad.magnetCalls = 0
	e.tick(31 * time.Second)
	if e.ad.magnetCalls != 1 {
		t.Fatalf("magnet list fetched %d times for 2 items, want 1", e.ad.magnetCalls)
	}
}

func TestRetriesThenParksAsFailedThenRelaunch(t *testing.T) {
	e := newEnv(t)
	e.ad.uploadErr = errors.New("boom")
	e.ad.upload = ready("Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "b.mkv", L: "L3"}}
	it := e.add("magnet", "m", "k", nil)

	e.tick(0) // attempt 1, retry in 10s
	if got := e.get(it.ID); got.Attempts != 1 || got.State != store.StatePending || !strings.Contains(got.LastError, "boom") {
		t.Fatalf("after 1st failure: %+v", got)
	}
	e.tick(5 * time.Second) // not due yet
	if len(e.ad.uploads) != 1 {
		t.Fatalf("retried too early: %d uploads", len(e.ad.uploads))
	}
	e.tick(6 * time.Second)  // attempt 2, retry in 20s
	e.tick(21 * time.Second) // attempt 3 = MaxRetries
	got := e.get(it.ID)
	if got.State != store.StateFailed || got.Attempts != 3 || got.FinishedAt == 0 {
		t.Fatalf("should be parked as failed: %+v", got)
	}

	e.tick(48 * time.Hour)
	if len(e.ad.uploads) != 3 {
		t.Fatalf("a failed item must not be retried: %d uploads", len(e.ad.uploads))
	}

	e.ad.uploadErr = nil
	if err := e.store.Relaunch(context.Background(), it.ID, e.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	e.tick(0)
	if got := e.get(it.ID); got.State != store.StateDone {
		t.Fatalf("after relaunch: %+v", got)
	}
}

// Regression: a failed magnet, resubmitted, then "Retry all failed": both
// items were pending at once and each sent every file to aria2.
func TestResubmitThenRelaunchAllSendsEachFileOnce(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	e.ad.uploadErr = errors.New("boom")
	e.ad.upload = ready("Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "a.mkv", L: "L1"}, {N: "b.mkv", L: "L2"}}
	old := e.add("magnet", "m", "btih:x", nil)
	e.tick(0)
	e.tick(11 * time.Second)
	e.tick(21 * time.Second)
	if got := e.get(old.ID); got.State != store.StateFailed {
		t.Fatalf("setup: item should have failed: %+v", got)
	}

	e.ad.uploadErr = nil
	e.add("magnet", "m", "btih:x", nil) // resubmitted: the old one is failed
	if _, err := e.store.RelaunchAll(ctx, e.clock.Unix()); err != nil {
		t.Fatal(err)
	}
	// One worker: a tick processes one item. Give every pending item a turn.
	for range 3 {
		e.tick(0)
	}

	if want := []string{"direct:L1", "direct:L2"}; !reflect.DeepEqual(e.dl.uris(), want) {
		t.Fatalf("aria2 got %v, want each file exactly once: %v", e.dl.uris(), want)
	}
}

func TestPartialFailureNeverDuplicatesDownloads(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = ready("Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "1.mkv", L: "L1"}, {N: "2.mkv", L: "L2"}, {N: "3.mkv", L: "L3"}}
	e.dl.failOn["direct:L2"] = &aria2.RPCError{Code: 1, Message: "Invalid URI"}
	it := e.add("magnet", "m", "k", nil)

	e.tick(0)
	got := e.get(it.ID)
	if got.State != store.StatePending || got.Stage != store.StageDispatch || got.FilesSent != 1 || got.Attempts != 1 {
		t.Fatalf("after partial failure: %+v", got)
	}

	e.tick(11 * time.Second)
	if want := []string{"direct:L1", "direct:L2", "direct:L3"}; !reflect.DeepEqual(e.dl.uris(), want) {
		t.Fatalf("aria2 got %v, want each file exactly once: %v", e.dl.uris(), want)
	}
	if len(e.ad.uploads) != 1 {
		t.Errorf("magnet re-uploaded %d times", len(e.ad.uploads))
	}
	if got := e.get(it.ID); got.State != store.StateDone {
		t.Fatalf("final: %+v", got)
	}
}

// An aria2 outage must pause everything and cost no item an attempt.
func TestOutagePausesWithoutCostingAttempts(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = ready("Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "1.mkv", L: "L1"}}
	e.dl.down = &aria2.UnavailableError{Err: errors.New("connection refused")}
	a := e.add("magnet", "m1", "k1", nil)

	e.tick(0)
	got := e.get(a.ID)
	if got.Attempts != 0 || got.State != store.StatePending || !strings.Contains(got.LastError, "aria2 unavailable") {
		t.Fatalf("outage should not count: %+v", got)
	}
	st := e.eng.Status()
	if st.Outage == "" || !st.PausedUntil.Equal(e.clock.Add(outageBaseDelay)) {
		t.Fatalf("status = %+v", st)
	}

	// While paused, nothing is processed, not even new items.
	e.ad.upload = notReady(8, "Other")
	b := e.add("magnet", "m2", "k2", nil)
	e.tick(10 * time.Second)
	if len(e.ad.uploads) != 1 {
		t.Fatalf("engine kept working during the pause: %d uploads", len(e.ad.uploads))
	}

	// Still down when the pause ends: the next pause is longer, still free.
	e.tick(21 * time.Second)
	if st := e.eng.Status(); !st.PausedUntil.Equal(e.clock.Add(2 * outageBaseDelay)) {
		t.Fatalf("backoff should double: %+v", st)
	}
	if got := e.get(a.ID); got.Attempts != 0 {
		t.Fatalf("attempts = %d", got.Attempts)
	}

	// aria2 is back.
	e.dl.mu.Lock()
	e.dl.down = nil
	e.dl.mu.Unlock()
	e.tick(time.Minute + time.Second)
	if got := e.get(a.ID); got.State != store.StateDone {
		t.Fatalf("after recovery: %+v", got)
	}
	e.tick(0) // one worker: the other item gets the next free slot
	if got := e.get(b.ID); got.Stage != store.StageWait {
		t.Fatalf("the other item should have progressed: %+v", got)
	}
	if st := e.eng.Status(); st.Outage != "" {
		t.Fatalf("outage should be cleared: %+v", st)
	}
}

func TestAccountWideErrorsAreOutages(t *testing.T) {
	for _, err := range []error{
		&alldebrid.Error{Code: string(alldebrid.CodeAuthBadAPIKey), Message: "bad key"},
		&alldebrid.Error{Code: string(alldebrid.CodeMaintenance)},
		&alldebrid.HTTPError{StatusCode: 503},
		&alldebrid.HTTPError{StatusCode: 429},
		&aria2.UnavailableError{Err: errors.New("x")},
		&aria2.RPCError{Message: "Unauthorized"},
		context.DeadlineExceeded,
	} {
		if !isOutage(err) {
			t.Errorf("%v should be an outage", err)
		}
	}
	for _, err := range []error{
		errors.New("boom"),
		&alldebrid.Error{Code: string(alldebrid.CodeLinkDown)},
		&alldebrid.Error{Code: string(alldebrid.CodeMagnetInvalidURI)},
		&aria2.RPCError{Message: "Invalid URI"},
	} {
		if isOutage(err) {
			t.Errorf("%v should be an item error", err)
		}
	}
}

func TestRateLimitPausesForAMinute(t *testing.T) {
	e := newEnv(t)
	e.ad.uploadErr = &alldebrid.HTTPError{StatusCode: 429}
	it := e.add("magnet", "m", "k", nil)

	e.tick(0)
	got := e.get(it.ID)
	if got.Attempts != 0 || got.State != store.StatePending || got.NextAttemptAt != e.clock.Add(time.Minute).Unix() {
		t.Fatalf("rate limited: %+v", got)
	}
}

func TestMagnetFailureAtAllDebridRestartsThenGivesUp(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = notReady(7, "Cool")
	it := e.add("magnet", "m", "k", nil)
	e.tick(0)
	e.ad.magnets[7] = alldebrid.Magnet{ID: 7, Status: "No peer after 30 minutes", StatusCode: 7}

	e.tick(31 * time.Second)
	if got := e.get(it.ID); got.Attempts != 1 || !strings.Contains(got.LastError, "No peer") {
		t.Fatalf("after 1st error: %+v", got)
	}
	e.tick(11 * time.Second)
	e.tick(21 * time.Second)
	if got := e.get(it.ID); got.State != store.StateFailed {
		t.Fatalf("should have given up: %+v", got)
	}
	if !reflect.DeepEqual(e.ad.restarts, []int64{7, 7}) {
		t.Fatalf("restarts = %v, want 2 (none on the final attempt)", e.ad.restarts)
	}
}

// Delayed file links are polled as state, never waited for inline.
func TestDelayedFileIsPolledNotAwaited(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = ready("Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "1.mkv", L: "L1"}, {N: "2.mkv", L: "L2"}}
	e.ad.unlock = func(link string) alldebrid.UnlockData {
		if link == "L2" {
			return alldebrid.UnlockData{Delayed: "d9"}
		}
		return alldebrid.UnlockData{Link: "direct:" + link}
	}
	e.ad.delayed["d9"] = &alldebrid.DelayedData{Status: alldebrid.DelayedDataStatusN1}
	it := e.add("magnet", "m", "k", nil)

	e.tick(0)
	got := e.get(it.ID)
	if got.State != store.StatePending || got.Stage != store.StageDispatch || got.FilesSent != 1 || got.Attempts != 0 ||
		got.NextAttemptAt != e.clock.Add(30*time.Second).Unix() {
		t.Fatalf("while the file is delayed: %+v", got)
	}

	e.tick(31 * time.Second) // still processing
	if got := e.get(it.ID); got.State != store.StatePending || len(e.dl.uris()) != 1 {
		t.Fatalf("still delayed: %+v", got)
	}
	if n := strings.Count(strings.Join(e.ad.unlocks, ","), "L2"); n != 1 {
		t.Fatalf("delayed file unlocked %d times, want once", n)
	}

	e.ad.delayed["d9"] = &alldebrid.DelayedData{Status: alldebrid.DelayedDataStatusN2, Link: "direct:L2"}
	e.tick(31 * time.Second)
	if got := e.get(it.ID); got.State != store.StateDone || !reflect.DeepEqual(e.dl.uris(), []string{"direct:L1", "direct:L2"}) {
		t.Fatalf("after ready: %+v %v", got, e.dl.uris())
	}
}

func TestFailedDelayedFileIsUnlockedAgain(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = ready("Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "1.mkv", L: "L1"}}
	unlocks := 0
	e.ad.unlock = func(link string) alldebrid.UnlockData {
		unlocks++
		if unlocks == 1 {
			return alldebrid.UnlockData{Delayed: "d1"}
		}
		return alldebrid.UnlockData{Link: "direct:" + link}
	}
	e.ad.delayed["d1"] = &alldebrid.DelayedData{Status: alldebrid.DelayedDataStatusN3}
	it := e.add("magnet", "m", "k", nil)

	e.tick(0)                // unlock -> delayed
	e.tick(31 * time.Second) // delayed failed -> error, delay forgotten
	if got := e.get(it.ID); got.Attempts != 1 || !strings.Contains(got.LastError, "could not prepare") {
		t.Fatalf("after failed delay: %+v", got)
	}
	e.tick(11 * time.Second) // unlocked afresh
	if got := e.get(it.ID); got.State != store.StateDone || unlocks != 2 {
		t.Fatalf("final: %+v, unlocks %d", got, unlocks)
	}
}

// A slow item must not hold up the others.
func TestSlowItemDoesNotBlockOthers(t *testing.T) {
	e := newEnv(t, 2)
	e.ad.upload = ready("Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "big.mkv", L: "BIG"}}
	gate := make(chan struct{})
	e.dl.block["direct:BIG"] = gate
	slow := e.add("magnet", "slow", "k1", nil)
	fast := e.add("link", "https://host/f.zip", "k2", nil)

	e.eng.Tick(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for e.get(fast.ID).State != store.StateDone {
		if time.Now().After(deadline) {
			t.Fatal("the fast item was blocked by the slow one")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// A new tick must not start the in-flight item a second time.
	e.eng.Tick(context.Background())
	time.Sleep(50 * time.Millisecond)
	e.ad.read(func(f *fakeAD) {
		if len(f.uploads) != 1 {
			t.Errorf("in-flight item processed twice: %d uploads", len(f.uploads))
		}
	})

	close(gate)
	e.eng.Drain()
	if got := e.get(slow.ID); got.State != store.StateDone {
		t.Fatalf("slow item: %+v", got)
	}
}

func TestTorrentFileIsUploadedThenDropped(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = notReady(9, "Linux")
	it := e.add("torrent", "linux.torrent", "k", []byte("d4:infod4:name1:aee"))

	e.tick(0)
	if !reflect.DeepEqual(e.ad.torrentNames, []string{"linux.torrent"}) || e.ad.torrentData[0] != "d4:infod4:name1:aee" {
		t.Fatalf("uploaded %v %v", e.ad.torrentNames, e.ad.torrentData)
	}
	if got := e.get(it.ID); got.Stage != store.StageWait || got.Name != "Linux" {
		t.Fatalf("item = %+v", got)
	}
	due, _ := e.store.Due(context.Background(), e.clock.Add(time.Hour).Unix())
	if len(due) != 1 || len(due[0].Torrent) != 0 {
		t.Fatal("torrent contents should be dropped once AllDebrid has them")
	}
}

func TestHosterLinks(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		e := newEnv(t)
		e.ad.unlock = func(string) alldebrid.UnlockData {
			return alldebrid.UnlockData{Link: "https://dl/f.zip", Filename: "f.zip"}
		}
		it := e.add("link", "https://1fichier.com/?x", "k", nil)
		e.tick(0)
		if got := e.get(it.ID); got.State != store.StateDone || got.Name != "f.zip" {
			t.Fatalf("item = %+v", got)
		}
		if c := e.dl.call(0); c.uri != "https://dl/f.zip" || c.opts["out"] != "f.zip" || c.opts["dir"] != "/dl" {
			t.Fatalf("aria2 call = %+v", c)
		}
	})
	t.Run("delayed", func(t *testing.T) {
		e := newEnv(t)
		e.ad.unlock = func(string) alldebrid.UnlockData {
			return alldebrid.UnlockData{Filename: "big.iso", Delayed: "123"}
		}
		e.ad.delayed["123"] = &alldebrid.DelayedData{Status: alldebrid.DelayedDataStatusN1}
		it := e.add("link", "https://host/big", "k", nil)

		e.tick(0)
		if got := e.get(it.ID); got.Stage != store.StageWait || len(e.dl.uris()) != 0 {
			t.Fatalf("while delayed: %+v", got)
		}
		e.ad.delayed["123"] = &alldebrid.DelayedData{Status: alldebrid.DelayedDataStatusN2, Link: "https://dl/big.iso"}
		e.tick(31 * time.Second)
		if got := e.get(it.ID); got.State != store.StateDone || !reflect.DeepEqual(e.dl.uris(), []string{"https://dl/big.iso"}) {
			t.Fatalf("after ready: %+v %v", got, e.dl.uris())
		}
	})
}

// A shutdown that starts right after aria2 accepted a download must not lose
// that progress: a restart would send the download again.
func TestShutdownAfterSendKeepsProgress(t *testing.T) {
	for _, kind := range []string{"link", "magnet"} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t)
			e.ad.upload = ready("Cool")
			e.ad.files[7] = []alldebrid.FileNode{{N: "a.mkv", L: "L1"}, {N: "b.mkv", L: "L2"}}
			it := e.add(kind, "https://host/f", "k", nil)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.dl.added = func(string) { cancel() } // SIGTERM while aria2 answers
			e.eng.Tick(ctx)
			e.eng.Drain()
			e.dl.added = nil

			e.tick(time.Hour) // "restart"
			e.tick(time.Hour)
			uris := e.dl.uris()
			if len(uris) != len(slices.Compact(slices.Sorted(slices.Values(uris)))) {
				t.Fatalf("a download was sent twice: %v", uris)
			}
			if got := e.get(it.ID); got.State != store.StateDone {
				t.Fatalf("item = %+v", got)
			}
		})
	}
}

// A hoster link already in aria2 is never sent again, even if the item's
// progress was not saved.
func TestSentLinkIsNotResent(t *testing.T) {
	e := newEnv(t)
	it := e.add("link", "https://host/f", "k", nil)
	if err := e.store.MarkSent(context.Background(), it.ID, it.Source, ""); err != nil {
		t.Fatal(err)
	}
	e.tick(0)
	if got := e.get(it.ID); got.State != store.StateDone || len(e.dl.uris()) != 0 || len(e.ad.unlocks) != 0 {
		t.Fatalf("item = %+v, aria2 %v, unlocks %v", got, e.dl.uris(), e.ad.unlocks)
	}
}

func TestCleanExpiresStuckAndDeletesOld(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	stuck := e.add("link", "stuck", "k1", nil)
	old := e.add("link", "old", "k2", nil)
	old.State, old.FinishedAt = store.StateDone, e.clock.Unix()
	if err := e.store.Save(ctx, &old, e.clock.Unix()); err != nil {
		t.Fatal(err)
	}

	e.clock = e.clock.Add(8 * 24 * time.Hour)
	e.eng.Clean(ctx)

	if _, err := e.store.Get(ctx, old.ID); !errors.Is(err, store.ErrNotFound) {
		t.Error("done item older than the retention should be deleted")
	}
	if got := e.get(stuck.ID); got.State != store.StateFailed {
		t.Errorf("item pending past the timeout should fail: %+v", got)
	}
}

// A long outage must keep pausing for the maximum delay, never overflow into
// a pause in the past.
func TestLongOutageKeepsMaxPause(t *testing.T) {
	e := newEnv(t)
	for range 100 {
		until := e.eng.enterOutage(errors.New("down"))
		if want := e.clock.Add(outageMaxDelay); until.After(want) || until.Before(e.clock.Add(outageBaseDelay)) {
			t.Fatalf("after %d failures: paused until %v, want at most %v", e.eng.outage.failures, until, want)
		}
		e.clock = until // the pause expires, the service is still down
	}
	if until := e.eng.enterOutage(errors.New("down")); !until.Equal(e.clock.Add(outageMaxDelay)) {
		t.Fatalf("paused until %v, want %v", until, e.clock.Add(outageMaxDelay))
	}
}

func TestBackoff(t *testing.T) {
	base := 10 * time.Second
	for attempts, want := range map[int]time.Duration{1: base, 2: 2 * base, 3: 4 * base, 30: time.Hour} {
		if got := backoff(base, attempts); got != want {
			t.Errorf("backoff(%d) = %v, want %v", attempts, got, want)
		}
	}
}

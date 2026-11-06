package metrics

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baptistecdr/debridge/internal/store"
)

type fakeStore struct {
	st  store.Stats
	err error
}

func (f *fakeStore) Stats(context.Context, int64) (store.Stats, error) { return f.st, f.err }

func scrape(t *testing.T, m *Metrics) string {
	t.Helper()
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/metrics", nil))
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	b, _ := io.ReadAll(rec.Body)
	return string(b)
}

func TestScrape(t *testing.T) {
	m := New()
	fs := &fakeStore{st: store.Stats{
		Items:         map[store.StateStage]int{{State: store.StatePending, Stage: store.StageWait}: 3},
		OldestPending: time.Now().Add(-time.Hour).Unix(),
		Due:           2,
	}}
	m.Register(Gauges{Version: "1.2.3", Workers: 4, Busy: func() int { return 1 }, Paused: func() bool { return true }, Store: fs})
	m.Observe("aria2", "add_uri", ResultOK, 20*time.Millisecond)

	out := scrape(t, m)
	for _, want := range []string{
		`debridge_build_info{version="1.2.3"} 1`,
		`debridge_workers 4`,
		`debridge_workers_busy 1`,
		`debridge_outage 1`,
		`debridge_store_up 1`,
		`debridge_items{stage="wait",state="pending"} 3`,
		`debridge_items{stage="submit",state="failed"} 0`, // every combination is present
		`debridge_items_due 2`,
		`debridge_submissions_total{result="queued"} 0`,
		`debridge_calls_total{op="add_uri",result="ok",service="aria2"} 1`,
		`debridge_call_duration_seconds_count{op="add_uri",service="aria2"} 1`,
		`go_goroutines`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if !strings.Contains(out, "debridge_oldest_pending_seconds 3600") && !strings.Contains(out, "debridge_oldest_pending_seconds 3601") {
		t.Error("oldest pending should be about an hour")
	}

	fs.err = errors.New("locked")
	out = scrape(t, m)
	if !strings.Contains(out, "debridge_store_up 0") || strings.Contains(out, "debridge_items{") {
		t.Error("a failing store should report store_up 0 and no item counts")
	}
}

// A labelled series must exist at 0 before its first event, or a graph of
// its increase misses that event (it would start at 1).
func TestEveryLabelledSeriesStartsAtZero(t *testing.T) {
	m := New()
	m.Register(Gauges{Busy: func() int { return 0 }, Paused: func() bool { return false }, Store: &fakeStore{}})
	out := scrape(t, m)
	for _, want := range []string{
		`debridge_items_added_total{kind="torrent"} 0`,
		`debridge_items_completed_total{kind="magnet"} 0`,
		`debridge_items_completed_total{kind="link"} 0`,
		`debridge_items_failed_total{kind="link",stage="wait"} 0`,
		`debridge_item_errors_total{stage="dispatch"} 0`,
		`debridge_item_duration_seconds_count{kind="magnet"} 0`,
		`debridge_calls_total{op="unlock",result="unavailable",service="alldebrid"} 0`,
		`debridge_calls_total{op="add_uri",result="ok",service="aria2"} 0`,
		`debridge_call_duration_seconds_count{op="add_uri",service="aria2"} 0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
}

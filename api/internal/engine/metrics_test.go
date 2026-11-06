package engine

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/baptistecdr/debridge/internal/aria2"
	"github.com/baptistecdr/debridge/internal/metrics"
	"github.com/baptistecdr/debridge/internal/store"
)

func expect(t *testing.T, what string, got, want float64) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestMetricsOfACompletedItem(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = func(string) alldebrid.UploadedMagnet {
		return alldebrid.UploadedMagnet{ID: 7, Name: "Cool", Ready: true, Size: 1000}
	}
	e.ad.files[7] = tree()
	e.add("magnet", "m", "k", nil)
	e.clock = e.clock.Add(90 * time.Second)

	e.tick(0)

	m := e.eng.m
	expect(t, "completed", testutil.ToFloat64(m.ItemsCompleted.WithLabelValues("magnet")), 1)
	expect(t, "bytes", testutil.ToFloat64(m.BytesCompleted), 1000)
	expect(t, "files sent", testutil.ToFloat64(m.FilesSent), 2)
	expect(t, "upload calls", testutil.ToFloat64(m.Calls.WithLabelValues("alldebrid", "upload_magnets", metrics.ResultOK)), 1)
	expect(t, "aria2 calls", testutil.ToFloat64(m.Calls.WithLabelValues("aria2", "add_uri", metrics.ResultOK)), 2)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/metrics", nil))
	if !strings.Contains(rec.Body.String(), `debridge_item_duration_seconds_count{kind="magnet"} 1`) {
		t.Error("the completion time should be observed once, for a magnet")
	}
}

func TestMetricsOfRetriesAndFailure(t *testing.T) {
	e := newEnv(t)
	e.ad.uploadErr = errors.New("boom")
	it := e.add("magnet", "m", "k", nil)
	for _, d := range []time.Duration{0, 11 * time.Second, 21 * time.Second} {
		e.tick(d)
	}
	if got := e.get(it.ID); got.State != store.StateFailed {
		t.Fatalf("item = %+v", got)
	}
	m := e.eng.m
	expect(t, "errors", testutil.ToFloat64(m.ItemErrors.WithLabelValues("submit")), 3)
	expect(t, "failed", testutil.ToFloat64(m.ItemsFailed.WithLabelValues("magnet", "submit")), 1)
	expect(t, "error calls", testutil.ToFloat64(m.Calls.WithLabelValues("alldebrid", "upload_magnets", metrics.ResultError)), 3)
	expect(t, "outages", testutil.ToFloat64(m.Outages), 0)
}

func TestMetricsOfAnOutage(t *testing.T) {
	e := newEnv(t)
	e.ad.upload = ready("Cool")
	e.ad.files[7] = []alldebrid.FileNode{{N: "1.mkv", L: "L1"}}
	e.dl.down = &aria2.UnavailableError{Err: errors.New("connection refused")}
	e.add("magnet", "m", "k", nil)

	e.tick(0)

	m := e.eng.m
	expect(t, "outages", testutil.ToFloat64(m.Outages), 1)
	expect(t, "unavailable calls", testutil.ToFloat64(m.Calls.WithLabelValues("aria2", "add_uri", metrics.ResultUnavailable)), 1)
	expect(t, "errors", testutil.ToFloat64(m.ItemErrors.WithLabelValues("dispatch")), 0)
	if !e.eng.Paused() {
		t.Error("engine should report the pause")
	}
	if e.eng.Busy() != 0 {
		t.Errorf("busy = %d after the tick drained", e.eng.Busy())
	}
}

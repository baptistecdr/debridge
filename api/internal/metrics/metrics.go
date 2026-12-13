// Package metrics exposes Debridge's activity in the Prometheus text format,
// for Telegraf's prometheus input (or Prometheus itself) to scrape.
//
// Counters count since the process started; graph them with a rate or a
// non-negative difference, which absorbs the reset on restart. Gauges are
// read at scrape time.
package metrics

import (
	"context"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/baptistecdr/debridge/internal/input"
	"github.com/baptistecdr/debridge/internal/store"
)

const namespace = "debridge"

// Call results, for CallsTotal.
const (
	ResultOK          = "ok"
	ResultError       = "error"       // the call failed for this item
	ResultUnavailable = "unavailable" // the service is down, rate limited or refuses the account
)

// Services and their operations, the labels of Calls and CallDuration.
const (
	ServiceAllDebrid = "alldebrid"
	ServiceAria2     = "aria2"

	OpUploadMagnets  = "upload_magnets"
	OpUploadTorrents = "upload_torrents"
	OpMagnets        = "magnets"
	OpMagnetFiles    = "magnet_files"
	OpRestartMagnet  = "restart_magnet"
	OpUnlock         = "unlock"
	OpDelayedLink    = "delayed_link"
	OpAddURI         = "add_uri"
	OpTellActive     = "tell_active"
	OpTellWaiting    = "tell_waiting"
	OpTellStopped    = "tell_stopped"
	OpRemoveResult   = "remove_result"
)

// operations lists every service and operation the engine calls.
var operations = map[string][]string{
	ServiceAllDebrid: {OpUploadMagnets, OpUploadTorrents, OpMagnets, OpMagnetFiles, OpRestartMagnet, OpUnlock, OpDelayedLink},
	ServiceAria2:     {OpAddURI, OpTellActive, OpTellWaiting, OpTellStopped, OpRemoveResult},
}

var (
	kinds  = []input.Kind{input.KindMagnet, input.KindTorrent, input.KindLink}
	stages = []store.Stage{store.StageSubmit, store.StageWait, store.StageDispatch}
)

// Metrics holds every metric Debridge updates as it works. The zero value is
// not usable: use New.
type Metrics struct {
	reg *prometheus.Registry

	Submissions    *prometheus.CounterVec // result: queued | duplicate | rejected
	ItemsAdded     *prometheus.CounterVec // kind
	ItemsCompleted *prometheus.CounterVec // kind
	ItemsFailed    *prometheus.CounterVec // kind, stage: retries exhausted
	ItemsExpired   prometheus.Counter     // pending for too long
	ItemsRelaunch  prometheus.Counter
	ItemsResent    prometheus.Counter
	ItemsDeleted   *prometheus.CounterVec // reason: user | retention
	ItemErrors     *prometheus.CounterVec // stage: errors that will be retried, or that exhausted the retries
	ItemDuration   *prometheus.HistogramVec
	BytesCompleted prometheus.Counter
	FilesSent      prometheus.Counter
	Requeued       prometheus.Counter // aria2 downloads added again after an HTTP 429
	Outages        prometheus.Counter

	Calls        *prometheus.CounterVec   // service, op, result
	CallDuration *prometheus.HistogramVec // service, op
}

// New creates the metrics, registered with a registry of their own.
func New() *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		Submissions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "submissions_total",
			Help: "Entries submitted through the API, by outcome (queued, duplicate, rejected).",
		}, []string{"result"}),
		ItemsAdded: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "items_added_total",
			Help: "Items queued, by kind (magnet, torrent, link).",
		}, []string{"kind"}),
		ItemsCompleted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "items_completed_total",
			Help: "Items whose files were all sent to aria2, by kind.",
		}, []string{"kind"}),
		ItemsFailed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "items_failed_total",
			Help: "Items parked as failed after exhausting their retries, by kind and stage.",
		}, []string{"kind", "stage"}),
		ItemsExpired: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "items_expired_total",
			Help: "Items marked failed because they stayed pending too long.",
		}),
		ItemsRelaunch: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "items_relaunched_total",
			Help: "Failed items relaunched by a user.",
		}),
		ItemsResent: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "items_resent_total",
			Help: "Done items sent to aria2 again by a user.",
		}),
		ItemsDeleted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "items_deleted_total",
			Help: "Items deleted, by a user or by the retention cleanup.",
		}, []string{"reason"}),
		ItemErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "item_errors_total",
			Help: "Errors that cost an item an attempt, by stage. Outages are counted apart.",
		}, []string{"stage"}),
		ItemDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "item_duration_seconds",
			Help:    "Time from queueing (or relaunch) to every file being sent to aria2, by kind.",
			Buckets: []float64{10, 30, 60, 120, 300, 600, 1800, 3600, 3 * 3600, 6 * 3600, 12 * 3600, 24 * 3600, 72 * 3600},
		}, []string{"kind"}),
		BytesCompleted: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "completed_bytes_total",
			Help: "Size, as AllDebrid reports it, of the items completed.",
		}),
		FilesSent: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "files_sent_total",
			Help: "Files handed to aria2.",
		}),
		Requeued: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "downloads_requeued_total",
			Help: "aria2 downloads that failed with HTTP 429 (rate limited) and were added to aria2 again.",
		}),
		Outages: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: namespace, Name: "outages_total",
			Help: "Times the engine paused because AllDebrid or aria2 was unavailable (each backoff step counts).",
		}),
		Calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace, Name: "calls_total",
			Help: "Calls to AllDebrid and aria2, by service, operation and result (ok, error, unavailable).",
		}, []string{"service", "op", "result"}),
		CallDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace, Name: "call_duration_seconds",
			Help:    "Duration of the calls to AllDebrid and aria2, by service and operation.",
			Buckets: []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30},
		}, []string{"service", "op"}),
	}
	m.reg.MustRegister(
		m.Submissions, m.ItemsAdded, m.ItemsCompleted, m.ItemsFailed, m.ItemsExpired, m.ItemsRelaunch, m.ItemsResent,
		m.ItemsDeleted, m.ItemErrors, m.ItemDuration, m.BytesCompleted, m.FilesSent, m.Requeued, m.Outages,
		m.Calls, m.CallDuration,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	m.initSeries()
	return m
}

// initSeries exports every label combination at 0 from the start. A series
// that only appears on its first event starts at 1: a graph of its
// increase (difference, rate) has no 0 to compare with, so it misses that
// event, and a dashboard shows nothing instead of 0 until then.
func (m *Metrics) initSeries() {
	for _, r := range []string{"queued", "duplicate", "rejected"} {
		m.Submissions.WithLabelValues(r)
	}
	for _, r := range []string{"user", "retention"} {
		m.ItemsDeleted.WithLabelValues(r)
	}
	for _, k := range kinds {
		m.ItemsAdded.WithLabelValues(string(k))
		m.ItemsCompleted.WithLabelValues(string(k))
		m.ItemDuration.WithLabelValues(string(k))
		for _, st := range stages {
			m.ItemsFailed.WithLabelValues(string(k), string(st))
		}
	}
	for _, st := range stages {
		m.ItemErrors.WithLabelValues(string(st))
	}
	for svc, ops := range operations {
		for _, op := range ops {
			m.CallDuration.WithLabelValues(svc, op)
			for _, r := range []string{ResultOK, ResultError, ResultUnavailable} {
				m.Calls.WithLabelValues(svc, op, r)
			}
		}
	}
}

// Observe records the outcome and duration of one call to a service.
func (m *Metrics) Observe(service, op, result string, d time.Duration) {
	m.Calls.WithLabelValues(service, op, result).Inc()
	m.CallDuration.WithLabelValues(service, op).Observe(d.Seconds())
}

// Gauges reads the values that are known at scrape time.
type Gauges struct {
	Version string
	Workers int
	// Busy returns how many workers are processing an item.
	Busy func() int
	// Paused returns whether an outage pauses the engine.
	Paused func() bool
	// Store reports the items by state and stage.
	Store interface {
		Stats(ctx context.Context, now int64) (store.Stats, error)
	}
}

// Register adds the scrape-time gauges.
func (m *Metrics) Register(g Gauges) {
	m.reg.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: namespace, Name: "build_info", Help: "Always 1; the version is a label.",
			ConstLabels: prometheus.Labels{"version": g.Version},
		}, func() float64 { return 1 }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: namespace, Name: "workers", Help: "Items that can be processed in parallel.",
		}, func() float64 { return float64(g.Workers) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: namespace, Name: "workers_busy", Help: "Workers processing an item.",
		}, func() float64 { return float64(g.Busy()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: namespace, Name: "outage", Help: "1 while an outage of AllDebrid or aria2 pauses the engine.",
		}, func() float64 {
			if g.Paused() {
				return 1
			}
			return 0
		}),
		&storeCollector{store: g.Store},
	)
}

// Handler serves the metrics.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{})
}

var (
	itemsDesc = prometheus.NewDesc(namespace+"_items",
		"Items in the queue, by state (pending, done, failed) and stage (submit, wait, dispatch).",
		[]string{"state", "stage"}, nil)
	oldestDesc = prometheus.NewDesc(namespace+"_oldest_pending_seconds",
		"How long the oldest pending item has been pending; 0 when none is.", nil, nil)
	dueDesc = prometheus.NewDesc(namespace+"_items_due",
		"Pending items whose next attempt is due: a backlog that keeps growing means too few workers.", nil, nil)
	storeUpDesc = prometheus.NewDesc(namespace+"_store_up",
		"1 if the database answered the metrics query.", nil, nil)
)

// storeCollector counts the items in the database at each scrape.
type storeCollector struct {
	store interface {
		Stats(ctx context.Context, now int64) (store.Stats, error)
	}
}

func (c *storeCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- itemsDesc
	ch <- oldestDesc
	ch <- dueDesc
	ch <- storeUpDesc
}

func (c *storeCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now()
	st, err := c.store.Stats(ctx, now.Unix())
	if err != nil {
		ch <- prometheus.MustNewConstMetric(storeUpDesc, prometheus.GaugeValue, 0)
		return
	}
	ch <- prometheus.MustNewConstMetric(storeUpDesc, prometheus.GaugeValue, 1)
	// Every combination, so that a state that empties drops to 0 instead of
	// disappearing from the graphs.
	for _, state := range []store.State{store.StatePending, store.StateDone, store.StateFailed} {
		for _, stage := range []store.Stage{store.StageSubmit, store.StageWait, store.StageDispatch} {
			n := st.Items[store.StateStage{State: state, Stage: stage}]
			ch <- prometheus.MustNewConstMetric(itemsDesc, prometheus.GaugeValue, float64(n), string(state), string(stage))
		}
	}
	var oldest float64
	if st.OldestPending > 0 {
		oldest = float64(max(now.Unix()-st.OldestPending, 0))
	}
	ch <- prometheus.MustNewConstMetric(oldestDesc, prometheus.GaugeValue, oldest)
	ch <- prometheus.MustNewConstMetric(dueDesc, prometheus.GaugeValue, float64(st.Due))
}

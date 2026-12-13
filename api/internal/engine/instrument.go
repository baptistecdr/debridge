package engine

import (
	"context"
	"time"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"

	"github.com/baptistecdr/debridge/internal/aria2"
	"github.com/baptistecdr/debridge/internal/metrics"
)

// instrumentedDebrid and instrumentedDownloader count and time every call
// to AllDebrid and aria2.
type instrumentedDebrid struct {
	next Debrid
	m    *metrics.Metrics
}

type instrumentedDownloader struct {
	next Downloader
	m    *metrics.Metrics
}

func observe(ctx context.Context, m *metrics.Metrics, service, op string, start time.Time, err error) {
	if err != nil && ctx.Err() != nil {
		return // interrupted by shutdown: says nothing about the service
	}
	result := metrics.ResultOK
	switch {
	case err == nil:
	case isOutage(err):
		result = metrics.ResultUnavailable
	default:
		result = metrics.ResultError
	}
	m.Observe(service, op, result, time.Since(start))
}

func (d instrumentedDebrid) UploadMagnets(ctx context.Context, magnets ...string) ([]alldebrid.UploadedMagnet, error) {
	start := time.Now()
	r, err := d.next.UploadMagnets(ctx, magnets...)
	observe(ctx, d.m, metrics.ServiceAllDebrid, metrics.OpUploadMagnets, start, err)
	return r, err
}

func (d instrumentedDebrid) UploadTorrentFiles(ctx context.Context, files ...alldebrid.TorrentFile) ([]alldebrid.UploadedMagnet, error) {
	start := time.Now()
	r, err := d.next.UploadTorrentFiles(ctx, files...)
	observe(ctx, d.m, metrics.ServiceAllDebrid, metrics.OpUploadTorrents, start, err)
	return r, err
}

func (d instrumentedDebrid) Magnets(ctx context.Context) ([]alldebrid.Magnet, error) {
	start := time.Now()
	r, err := d.next.Magnets(ctx)
	observe(ctx, d.m, metrics.ServiceAllDebrid, metrics.OpMagnets, start, err)
	return r, err
}

func (d instrumentedDebrid) MagnetFiles(ctx context.Context, ids ...int64) ([]alldebrid.MagnetFiles, error) {
	start := time.Now()
	r, err := d.next.MagnetFiles(ctx, ids...)
	observe(ctx, d.m, metrics.ServiceAllDebrid, metrics.OpMagnetFiles, start, err)
	return r, err
}

func (d instrumentedDebrid) RestartMagnet(ctx context.Context, id int64) error {
	start := time.Now()
	err := d.next.RestartMagnet(ctx, id)
	observe(ctx, d.m, metrics.ServiceAllDebrid, metrics.OpRestartMagnet, start, err)
	return err
}

func (d instrumentedDebrid) Unlock(ctx context.Context, link, password string) (*alldebrid.UnlockData, error) {
	start := time.Now()
	r, err := d.next.Unlock(ctx, link, password)
	observe(ctx, d.m, metrics.ServiceAllDebrid, metrics.OpUnlock, start, err)
	return r, err
}

func (d instrumentedDebrid) DelayedLink(ctx context.Context, id string) (*alldebrid.DelayedData, error) {
	start := time.Now()
	r, err := d.next.DelayedLink(ctx, id)
	observe(ctx, d.m, metrics.ServiceAllDebrid, metrics.OpDelayedLink, start, err)
	return r, err
}

func (d instrumentedDownloader) AddURI(ctx context.Context, uri string, opts map[string]string) (string, error) {
	start := time.Now()
	r, err := d.next.AddURI(ctx, uri, opts)
	observe(ctx, d.m, metrics.ServiceAria2, metrics.OpAddURI, start, err)
	return r, err
}

func (d instrumentedDownloader) Active(ctx context.Context) ([]aria2.Download, error) {
	start := time.Now()
	r, err := d.next.Active(ctx)
	observe(ctx, d.m, metrics.ServiceAria2, metrics.OpTellActive, start, err)
	return r, err
}

func (d instrumentedDownloader) Waiting(ctx context.Context, num int) ([]aria2.Download, error) {
	start := time.Now()
	r, err := d.next.Waiting(ctx, num)
	observe(ctx, d.m, metrics.ServiceAria2, metrics.OpTellWaiting, start, err)
	return r, err
}

func (d instrumentedDownloader) Stopped(ctx context.Context, num int) ([]aria2.Download, error) {
	start := time.Now()
	r, err := d.next.Stopped(ctx, num)
	observe(ctx, d.m, metrics.ServiceAria2, metrics.OpTellStopped, start, err)
	return r, err
}

func (d instrumentedDownloader) RemoveResult(ctx context.Context, gid string) error {
	start := time.Now()
	err := d.next.RemoveResult(ctx, gid)
	observe(ctx, d.m, metrics.ServiceAria2, metrics.OpRemoveResult, start, err)
	return err
}

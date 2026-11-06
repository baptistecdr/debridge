package engine

import (
	"context"
	"time"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"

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

const (
	serviceAllDebrid = "alldebrid"
	serviceAria2     = "aria2"
)

func (d instrumentedDebrid) UploadMagnets(ctx context.Context, magnets ...string) ([]alldebrid.UploadedMagnet, error) {
	start := time.Now()
	r, err := d.next.UploadMagnets(ctx, magnets...)
	observe(ctx, d.m, serviceAllDebrid, "upload_magnets", start, err)
	return r, err
}

func (d instrumentedDebrid) UploadTorrentFiles(ctx context.Context, files ...alldebrid.TorrentFile) ([]alldebrid.UploadedMagnet, error) {
	start := time.Now()
	r, err := d.next.UploadTorrentFiles(ctx, files...)
	observe(ctx, d.m, serviceAllDebrid, "upload_torrents", start, err)
	return r, err
}

func (d instrumentedDebrid) Magnets(ctx context.Context) ([]alldebrid.Magnet, error) {
	start := time.Now()
	r, err := d.next.Magnets(ctx)
	observe(ctx, d.m, serviceAllDebrid, "magnets", start, err)
	return r, err
}

func (d instrumentedDebrid) MagnetFiles(ctx context.Context, ids ...int64) ([]alldebrid.MagnetFiles, error) {
	start := time.Now()
	r, err := d.next.MagnetFiles(ctx, ids...)
	observe(ctx, d.m, serviceAllDebrid, "magnet_files", start, err)
	return r, err
}

func (d instrumentedDebrid) RestartMagnet(ctx context.Context, id int64) error {
	start := time.Now()
	err := d.next.RestartMagnet(ctx, id)
	observe(ctx, d.m, serviceAllDebrid, "restart_magnet", start, err)
	return err
}

func (d instrumentedDebrid) Unlock(ctx context.Context, link, password string) (*alldebrid.UnlockData, error) {
	start := time.Now()
	r, err := d.next.Unlock(ctx, link, password)
	observe(ctx, d.m, serviceAllDebrid, "unlock", start, err)
	return r, err
}

func (d instrumentedDebrid) DelayedLink(ctx context.Context, id string) (*alldebrid.DelayedData, error) {
	start := time.Now()
	r, err := d.next.DelayedLink(ctx, id)
	observe(ctx, d.m, serviceAllDebrid, "delayed_link", start, err)
	return r, err
}

func (d instrumentedDownloader) AddURI(ctx context.Context, uri string, opts map[string]string) (string, error) {
	start := time.Now()
	r, err := d.next.AddURI(ctx, uri, opts)
	observe(ctx, d.m, serviceAria2, "add_uri", start, err)
	return r, err
}

package engine

import (
	"context"
	"sync"
	"time"

	"github.com/baptistecdr/debridge/internal/aria2"
)

// The UI shows what aria2 does with the files of each item. The engine keeps
// a snapshot of aria2's downloads, so listing items never waits on aria2,
// and refreshes it on every tick while the list was viewed recently: nobody
// looking means no polling.
const (
	viewedWindow = 30 * time.Second
	// aria2 lists every active download; waiting and stopped ones are
	// capped. aria2 keeps the last 1000 stopped downloads by default.
	listLimit = 1000
)

// Download states of an item, from the most to the least urgent.
const (
	DownloadError    = "error"       // a file failed or was removed in aria2
	DownloadActive   = "downloading" // at least one file is downloading
	DownloadQueued   = "queued"      // files wait in aria2's queue
	DownloadPaused   = "paused"      // files are paused in aria2
	DownloadComplete = "complete"    // every file aria2 still knows is complete
	DownloadUnknown  = "unknown"     // aria2 no longer knows any of the files

	removedError = "removed in aria2"
)

// Downloads sums up aria2's downloads of one item's files.
type Downloads struct {
	State string `json:"state"`
	Files int    `json:"files"` // files with a recorded aria2 download

	Active   int `json:"active"`
	Queued   int `json:"queued"`
	Paused   int `json:"paused"`
	Complete int `json:"complete"`
	Failed   int `json:"failed"`
	Missing  int `json:"missing"` // aria2 forgot them (purged results, restart)

	TotalBytes     int64  `json:"totalBytes"`
	CompletedBytes int64  `json:"completedBytes"`
	Speed          int64  `json:"speed"` // bytes per second
	Error          string `json:"error,omitempty"`
}

type downloadSnapshot struct {
	mu     sync.Mutex
	viewed time.Time
	byGID  map[string]aria2.Download // nil until aria2 answered
}

// Downloads sums up the downloads with these GIDs. It returns nil when
// aria2's state is not known (not read yet, or unreachable) or gids is
// empty. Calling it asks the engine to keep the snapshot fresh.
func (e *Engine) Downloads(gids []string) *Downloads {
	s := &e.dls
	s.mu.Lock()
	defer s.mu.Unlock()
	s.viewed = e.now()
	if s.byGID == nil || len(gids) == 0 {
		return nil
	}
	d := &Downloads{Files: len(gids)}
	for _, gid := range gids {
		dl, ok := s.byGID[gid]
		if !ok {
			d.Missing++
			continue
		}
		d.TotalBytes += int64(dl.TotalLength)
		d.CompletedBytes += int64(dl.CompletedLength)
		d.Speed += int64(dl.DownloadSpeed)
		switch dl.Status {
		case "active":
			d.Active++
		case "waiting":
			d.Queued++
		case "paused":
			d.Paused++
		case "complete":
			d.Complete++
		default: // error, removed
			d.Failed++
			if d.Error == "" {
				d.Error = downloadError(&dl)
			}
		}
	}
	switch {
	case d.Failed > 0:
		d.State = DownloadError
	case d.Active > 0:
		d.State = DownloadActive
	case d.Queued > 0:
		d.State = DownloadQueued
	case d.Paused > 0:
		d.State = DownloadPaused
	case d.Complete > 0:
		d.State = DownloadComplete
	default:
		d.State = DownloadUnknown
	}
	return d
}

func downloadError(d *aria2.Download) string {
	switch {
	case d.Status == "removed":
		return removedError
	case d.ErrorMessage != "":
		return d.ErrorMessage
	default:
		return "aria2 error " + d.ErrorCode
	}
}

// RefreshDownloads reads aria2's downloads into the snapshot, if the list
// was viewed recently.
func (e *Engine) RefreshDownloads(ctx context.Context) {
	e.dls.mu.Lock()
	wanted := !e.dls.viewed.IsZero() && e.now().Sub(e.dls.viewed) < viewedWindow
	e.dls.mu.Unlock()
	if !wanted {
		return
	}
	byGID, err := e.readDownloads(ctx)
	if err != nil && ctx.Err() == nil {
		e.log.Debug("list aria2 downloads", "err", err)
	}
	e.dls.mu.Lock()
	e.dls.byGID = byGID // nil on error: the UI then shows no aria2 state
	e.dls.mu.Unlock()
}

func (e *Engine) readDownloads(ctx context.Context) (map[string]aria2.Download, error) {
	active, err := e.dl.Active(ctx)
	if err != nil {
		return nil, err
	}
	waiting, err := e.dl.Waiting(ctx, listLimit)
	if err != nil {
		return nil, err
	}
	stopped, err := e.dl.Stopped(ctx, listLimit)
	if err != nil {
		return nil, err
	}
	out := make(map[string]aria2.Download, len(active)+len(waiting)+len(stopped))
	for _, list := range [][]aria2.Download{active, waiting, stopped} {
		for i := range list {
			out[list[i].GID] = list[i]
		}
	}
	return out, nil
}

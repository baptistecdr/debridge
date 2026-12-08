package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"

	"github.com/baptistecdr/debridge/internal/input"
	"github.com/baptistecdr/debridge/internal/store"
)

// submit hands the item to AllDebrid. done is true only for hoster links
// that were unlocked and sent to aria2 immediately.
func (e *Engine) submit(ctx context.Context, it *store.Item) (done bool, err error) {
	switch input.Kind(it.Kind) {
	case input.KindLink:
		return e.submitLink(ctx, it)
	case input.KindMagnet:
		res, err := e.ad.UploadMagnets(ctx, it.Source)
		if err != nil {
			return false, err
		}
		return false, e.accepted(it, res)
	case input.KindTorrent:
		res, err := e.ad.UploadTorrentFiles(ctx, alldebrid.TorrentFile{Name: it.Source, Content: bytes.NewReader(it.Torrent)})
		if err != nil {
			return false, err
		}
		if err := e.accepted(it, res); err != nil {
			return false, err
		}
		it.Torrent = nil // AllDebrid has it now
		return false, nil
	}
	return false, fmt.Errorf("unknown kind %q", it.Kind)
}

// accepted records AllDebrid's answer to an upload and picks the next stage.
func (e *Engine) accepted(it *store.Item, res []alldebrid.UploadedMagnet) error {
	if len(res) != 1 {
		return fmt.Errorf("AllDebrid returned %d results for 1 upload", len(res))
	}
	r := &res[0]
	if r.Error.Code != "" {
		return &r.Error
	}
	it.MagnetID = r.ID
	it.Size = r.Size
	if r.Name != "" && r.Name != "noname" {
		it.Name = r.Name
	}
	if r.Ready {
		// Already cached at AllDebrid: no need to wait.
		it.Stage, it.ADStatus, it.ADStatusCode, it.Progress = store.StageDispatch, "Ready", alldebrid.MagnetReady, 100
	} else {
		it.Stage = store.StageWait
	}
	return nil
}

func (e *Engine) submitLink(ctx context.Context, it *store.Item) (bool, error) {
	if sent, err := e.linkSent(ctx, it); sent || err != nil {
		return sent, err
	}
	u, err := e.ad.Unlock(ctx, it.Source, "")
	if err != nil {
		return false, err
	}
	if u.Filename != "" {
		it.Name = u.Filename
	}
	it.Size = u.Filesize
	it.FilesTotal = 1
	if isDelayed(u.Delayed.String()) {
		it.DelayedID, it.Stage = u.Delayed.String(), store.StageWait
		return false, nil
	}
	return true, e.sendLink(ctx, it, u.Link)
}

func isDelayed(id string) bool { return id != "" && id != "0" }

// linkSent reports whether a hoster link already reached aria2, e.g. when the
// item's progress could not be saved afterwards, so it is never sent twice.
func (e *Engine) linkSent(ctx context.Context, it *store.Item) (bool, error) {
	sent, err := e.store.SentFiles(ctx, it.ID)
	return sent[it.Source], err
}

func (e *Engine) sendLink(ctx context.Context, it *store.Item, link string) error {
	opts := map[string]string{}
	if e.cfg.DownloadDir != "" {
		opts["dir"] = e.cfg.DownloadDir
	}
	if it.Name != "" {
		opts["out"] = safeName(it.Name)
	}
	gid, err := e.dl.AddURI(ctx, link, opts)
	if err != nil {
		return err
	}
	e.m.FilesSent.Inc()
	// aria2 has the link: record it even if shutdown has begun.
	return e.store.MarkSent(context.WithoutCancel(ctx), it.ID, it.Source, gid)
}

// wait checks whether AllDebrid has the files ready. done is only ever true
// for hoster links, which are handed to aria2 as soon as they are ready.
func (e *Engine) wait(ctx context.Context, it *store.Item, st *tickState) (done, waiting bool, err error) {
	if input.Kind(it.Kind) == input.KindLink {
		return e.waitLink(ctx, it)
	}
	m, err := e.magnetStatus(ctx, st, it.MagnetID)
	if err != nil {
		return false, false, err
	}
	it.ADStatus, it.ADStatusCode, it.Size = m.Status, m.StatusCode, max(m.Size, it.Size)
	it.Progress = progress(&m)
	if m.Filename != "" {
		it.Name = m.Filename
	}
	switch {
	case m.IsError():
		// Ask AllDebrid to try again, unless we are about to give up anyway.
		if it.Attempts+1 < e.cfg.MaxRetries {
			if err := e.ad.RestartMagnet(ctx, it.MagnetID); err != nil {
				e.log.Warn("restart magnet", "magnetId", it.MagnetID, "err", err)
			}
		}
		return false, false, fmt.Errorf("AllDebrid: %s", m.Status)
	case m.IsReady():
		it.Stage, it.Progress = store.StageDispatch, 100
		return false, false, nil
	}
	return false, true, nil
}

func (e *Engine) waitLink(ctx context.Context, it *store.Item) (done, waiting bool, err error) {
	if sent, err := e.linkSent(ctx, it); sent || err != nil {
		return sent, false, err
	}
	d, err := e.ad.DelayedLink(ctx, it.DelayedID)
	if err != nil {
		return false, false, err
	}
	switch int(d.Status) {
	case alldebrid.DelayedReady:
		if err := e.sendLink(ctx, it, d.Link); err != nil {
			return false, false, err
		}
		return true, false, nil
	case alldebrid.DelayedFailed:
		return false, false, errors.New("AllDebrid could not prepare the link")
	}
	return false, true, nil
}

func progress(m *alldebrid.Magnet) float64 {
	p := m.ProcessingPerc
	if p == 0 && m.Size > 0 {
		p = float64(m.Downloaded) / float64(m.Size) * 100
	}
	return min(max(p, 0), 100)
}

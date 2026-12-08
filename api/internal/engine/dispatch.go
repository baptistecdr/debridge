package engine

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"

	"github.com/baptistecdr/debridge/internal/store"
)

type file struct {
	link string // AllDebrid link to unlock; also the idempotency key
	name string
	dir  string // sub-directory inside the torrent, "" for the root
}

// dispatch unlocks every file of a ready magnet and queues it in aria2.
//
// Files already sent by an earlier attempt are skipped, so a retry after a
// partial failure never creates duplicate downloads. A file AllDebrid
// prepares asynchronously (a delayed link) is remembered and polled on the
// next attempts instead of being waited for: waiting is true until every
// file has been sent.
func (e *Engine) dispatch(ctx context.Context, it *store.Item) (done, waiting bool, err error) {
	res, err := e.ad.MagnetFiles(ctx, it.MagnetID)
	if err != nil {
		return false, false, err
	}
	if len(res) != 1 {
		return false, false, fmt.Errorf("AllDebrid returned %d file lists for 1 magnet", len(res))
	}
	if res[0].Error.Code != "" {
		return false, false, &res[0].Error
	}
	tree := res[0].Files
	var files []file
	collect(tree, "", &files)
	files = e.filter(files)
	it.FilesTotal = len(files)
	// A tree that is a single top-level folder already carries the torrent's
	// name; wrapping it in another folder would nest "Name/Name".
	wrap := len(tree) != 1 || len(tree[0].E) == 0

	sent, err := e.store.SentFiles(ctx, it.ID)
	if err != nil {
		return false, false, err
	}
	delays, err := e.store.Delays(ctx, it.ID)
	if err != nil {
		return false, false, err
	}
	for _, f := range files {
		if sent[f.link] {
			continue
		}
		direct, ready, err := e.directLink(ctx, it, f, delays[f.link])
		if err != nil {
			return false, false, fmt.Errorf("%s: %w", f.name, err)
		}
		if !ready {
			waiting = true
			continue
		}
		opts := map[string]string{"out": safeName(f.name)}
		if dir := e.targetDir(it, f, len(files), wrap); dir != "" {
			opts["dir"] = dir
		}
		gid, err := e.dl.AddURI(ctx, direct, opts)
		if err != nil {
			return false, false, fmt.Errorf("%s: %w", f.name, err)
		}
		// aria2 has the file: record it even if shutdown has begun.
		if err := e.store.MarkSent(context.WithoutCancel(ctx), it.ID, f.link, gid); err != nil {
			return false, false, err
		}
		e.log.Info("sent to aria2", "item", it.ID, "file", f.name)
		e.m.FilesSent.Inc()
	}
	return !waiting, waiting, nil
}

// directLink returns the download link of one file, or ready=false while
// AllDebrid is still preparing it.
func (e *Engine) directLink(ctx context.Context, it *store.Item, f file, delayedID string) (link string, ready bool, err error) {
	if delayedID != "" {
		d, err := e.ad.DelayedLink(ctx, delayedID)
		if err != nil {
			return "", false, err
		}
		switch int(d.Status) {
		case alldebrid.DelayedReady:
			return d.Link, true, nil
		case alldebrid.DelayedFailed:
			// Forget it, so the next attempt unlocks the file afresh.
			if err := e.store.ClearDelay(ctx, it.ID, f.link); err != nil {
				return "", false, err
			}
			return "", false, errors.New("AllDebrid could not prepare the link")
		}
		return "", false, nil
	}
	u, err := e.ad.Unlock(ctx, f.link, "")
	if err != nil {
		return "", false, err
	}
	if id := u.Delayed.String(); isDelayed(id) {
		return "", false, e.store.SetDelay(context.WithoutCancel(ctx), it.ID, f.link, id)
	}
	return u.Link, true, nil
}

// collect flattens AllDebrid's file tree into a list of files.
func collect(nodes []alldebrid.FileNode, dir string, out *[]file) {
	for i := range nodes {
		n := &nodes[i]
		if len(n.E) > 0 {
			collect(n.E, path.Join(dir, safeName(n.N)), out)
		} else if n.L != "" {
			*out = append(*out, file{link: n.L, name: n.N, dir: dir})
		}
	}
}

func (e *Engine) filter(files []file) []file {
	kept := files[:0]
	for _, f := range files {
		if e.excluded(f.name) {
			e.log.Info("file excluded", "file", f.name)
			continue
		}
		kept = append(kept, f)
	}
	return kept
}

// excluded reports whether a file name matches an exclude pattern, ignoring
// case, so "*.nfo" also skips "Movie.NFO".
func (e *Engine) excluded(name string) bool {
	name = strings.ToLower(name)
	for _, p := range e.cfg.Exclude {
		if ok, _ := path.Match(strings.ToLower(p), name); ok {
			return true
		}
	}
	return false
}

// targetDir keeps a torrent's folder structure under <DownloadDir>/<name>/.
// Single-file torrents go straight into DownloadDir, and a tree that is
// already one named folder (wrap=false) is not wrapped a second time.
func (e *Engine) targetDir(it *store.Item, f file, total int, wrap bool) string {
	base := e.cfg.DownloadDir
	if base == "" {
		return ""
	}
	if total == 1 && f.dir == "" {
		return base
	}
	if !wrap {
		return path.Join(base, f.dir)
	}
	return path.Join(base, safeName(it.Name), f.dir)
}

// safeName makes a single path component safe to use under a download dir.
func safeName(s string) string {
	s = strings.NewReplacer("/", "_", "\\", "_", "\x00", "").Replace(s)
	s = strings.TrimSpace(s)
	if s == "" || s == "." || s == ".." {
		return "_"
	}
	return s
}

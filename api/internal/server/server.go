// Package server exposes the HTTP API under /api and serves the frontend.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/baptistecdr/debridge/internal/auth"
	"github.com/baptistecdr/debridge/internal/engine"
	"github.com/baptistecdr/debridge/internal/input"
	"github.com/baptistecdr/debridge/internal/metrics"
	"github.com/baptistecdr/debridge/internal/store"
)

const (
	maxBody      = 64 << 20
	maxLinksText = 1 << 20
	maxEntries   = 500
	// responseTimeout is how long add may take to answer once the upload is read.
	responseTimeout = time.Minute
	// csrfHeader must be present on every state-changing request. A browser
	// only lets same-origin scripts set it, so a malicious site cannot forge
	// requests with the user's Cloudflare Access cookie.
	csrfHeader = "X-Requested-With"
	csrfValue  = "debridge"
)

// Engine is what the server needs from the background engine.
type Engine interface {
	Wake()
	Status() engine.Status
	// Downloads sums up aria2's downloads with these GIDs; nil if unknown.
	Downloads(gids []string) *engine.Downloads
}

// listedItem is an item as the list shows it, with its aria2 downloads.
type listedItem struct {
	store.Item
	Aria2 *engine.Downloads `json:"aria2,omitempty"`
}

// Info is what the UI needs to know about the server's policies.
type Info struct {
	Version       string `json:"version"`
	MaxRetries    int    `json:"maxRetries"`
	RetentionDays int    `json:"retentionDays"`
	PollSeconds   int    `json:"pollSeconds"`
}

type Server struct {
	store *store.Store
	eng   Engine
	info  Info
	m     *metrics.Metrics
	log   *slog.Logger
	now   func() time.Time
}

// New returns the HTTP handler. static serves the frontend; it is not
// authenticated by the app (Cloudflare Access fronts the whole host). The
// metrics are served elsewhere (see metrics.Metrics.Handler); m may be nil.
func New(s *store.Store, eng Engine, a auth.Authenticator, info Info, m *metrics.Metrics, static http.Handler, log *slog.Logger) http.Handler {
	if m == nil {
		m = metrics.New()
	}
	srv := &Server{store: s, eng: eng, info: info, m: m, log: log, now: time.Now}
	api := http.NewServeMux()
	api.HandleFunc("GET /api/me", srv.me)
	api.HandleFunc("GET /api/status", srv.status)
	api.HandleFunc("GET /api/items", srv.list)
	api.HandleFunc("POST /api/items", srv.add)
	api.HandleFunc("POST /api/items/retry-failed", srv.retryFailed)
	api.HandleFunc("POST /api/items/{id}/retry", srv.retry)
	api.HandleFunc("POST /api/items/{id}/resend", srv.resend)
	api.HandleFunc("DELETE /api/items/{id}", srv.remove)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", srv.health)
	mux.Handle("/api/", noStore(auth.Middleware(a)(csrf(api))))
	mux.Handle("/", static)
	return securityHeaders(mux)
}

// securityHeaders forbids framing (clickjacking), restricts the page to its
// own scripts, styles and API, and disables MIME sniffing and referrers.
func securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
		"connect-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func csrf(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if r.Header.Get(csrfHeader) != csrfValue {
				writeErr(w, http.StatusForbidden, "missing "+csrfHeader+" header")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.store.Ping(r.Context()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Email string `json:"email"`
		Info
	}{user(r), s.info})
}

func (s *Server) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.eng.Status())
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.List(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	gids, err := s.store.GIDs(r.Context())
	if err != nil {
		s.internal(w, err)
		return
	}
	out := make([]listedItem, len(items))
	for i := range items {
		out[i] = listedItem{Item: items[i]}
		if g := gids[items[i].ID]; len(g) > 0 {
			out[i].Aria2 = s.eng.Downloads(g)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// Result is the outcome for one submitted entry.
type Result struct {
	Name   string `json:"name"`
	Status string `json:"status"` // queued | duplicate | rejected
	ID     int64  `json:"id,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (s *Server) add(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	entries, err := readEntries(r)
	// The server's WriteTimeout counts from the request headers, so a slow
	// upload would leave no time to answer: restart it now the body is read.
	// Unsupported in tests (httptest.ResponseRecorder); nothing to do then.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(responseTimeout))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeErr(w, http.StatusRequestEntityTooLarge, "request too large")
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(entries) == 0 {
		writeErr(w, http.StatusBadRequest, "nothing submitted: add magnet links, URLs or .torrent files")
		return
	}

	results := make([]Result, 0, len(entries))
	var queued []int64
	for i := range entries {
		e := &entries[i]
		name := e.Name
		if name == "" {
			name = e.Source
		}
		if e.Err != "" {
			results = append(results, Result{Name: name, Status: "rejected", Error: e.Err})
			continue
		}
		it := store.Item{Kind: string(e.Kind), Source: e.Source, Name: e.Name, Key: e.Key, Torrent: e.Torrent}
		switch err := s.store.Create(r.Context(), &it, s.now().Unix()); {
		case errors.Is(err, store.ErrDuplicate):
			results = append(results, Result{Name: name, Status: "duplicate", ID: it.ID, Error: "already queued"})
		case err != nil:
			s.internal(w, err)
			return
		default:
			s.m.ItemsAdded.WithLabelValues(it.Kind).Inc()
			queued = append(queued, it.ID)
			results = append(results, Result{Name: name, Status: "queued", ID: it.ID})
		}
	}
	for i := range results {
		s.m.Submissions.WithLabelValues(results[i].Status).Inc()
	}
	if len(queued) > 0 {
		s.log.Info("items added", "user", user(r), "ids", queued)
		s.eng.Wake()
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

var errTooMany = fmt.Errorf("too many entries (max %d)", maxEntries)

// readEntries accepts multipart/form-data (field "links" for text, field
// "files" for uploads) or application/json ({"links": "..."}). Limits are
// enforced while reading, before any expensive parsing.
func readEntries(r *http.Request) ([]input.Entry, error) {
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var body struct {
			Links string `json:"links"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, errors.New("invalid JSON")
		}
		return parseLinks(body.Links)
	}
	// The body is already capped by MaxBytesReader (see add); parts beyond
	// 8 MB go to temporary files, removed below.
	if err := r.ParseMultipartForm(8 << 20); err != nil { //nolint:gosec // G120: body capped by http.MaxBytesReader in add
		return nil, err
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	files := r.MultipartForm.File["files"]
	if len(files) > maxEntries {
		return nil, errTooMany
	}
	entries, err := parseLinks(r.FormValue("links"))
	if err != nil {
		return nil, err
	}
	for _, fh := range files {
		data, err := readPart(fh)
		if err != nil {
			return nil, err
		}
		entries = append(entries, input.ParseFile(fh.Filename, data)...)
		if len(entries) > maxEntries {
			return nil, errTooMany
		}
	}
	return entries, nil
}

func parseLinks(text string) ([]input.Entry, error) {
	if len(text) > maxLinksText {
		return nil, fmt.Errorf("links text too large (max %d MB)", maxLinksText>>20)
	}
	entries := input.ParseText(text)
	if len(entries) > maxEntries {
		return nil, errTooMany
	}
	return entries, nil
}

func readPart(fh *multipart.FileHeader) ([]byte, error) {
	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, input.MaxTorrentSize+1))
}

func (s *Server) retry(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	switch err := s.store.Relaunch(r.Context(), id, s.now().Unix()); {
	case err == nil:
		s.log.Info("item relaunched", "user", user(r), "id", id)
		s.m.ItemsRelaunch.Inc()
		s.eng.Wake()
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "only failed items can be relaunched")
	case errors.Is(err, store.ErrDuplicate):
		writeErr(w, http.StatusConflict, "already queued as another item")
	default:
		s.internal(w, err)
	}
}

func (s *Server) resend(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	switch err := s.store.Resend(r.Context(), id, s.now().Unix()); {
	case err == nil:
		s.log.Info("item resent", "user", user(r), "id", id)
		s.m.ItemsResent.Inc()
		s.eng.Wake()
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "only done items can be resent")
	case errors.Is(err, store.ErrDuplicate):
		writeErr(w, http.StatusConflict, "already queued as another item")
	default:
		s.internal(w, err)
	}
}

func (s *Server) retryFailed(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.RelaunchAll(r.Context(), s.now().Unix())
	if err != nil {
		s.internal(w, err)
		return
	}
	s.m.ItemsRelaunch.Add(float64(n))
	if n > 0 {
		s.log.Info("failed items relaunched", "user", user(r), "count", n)
		s.eng.Wake()
	}
	writeJSON(w, http.StatusOK, map[string]int64{"relaunched": n})
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	switch err := s.store.Delete(r.Context(), id); {
	case err == nil:
		s.log.Info("item deleted", "user", user(r), "id", id)
		s.m.ItemsDeleted.WithLabelValues("user").Inc()
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	default:
		s.internal(w, err)
	}
}

func user(r *http.Request) string {
	u, _ := auth.FromContext(r.Context())
	return u.Email
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid item id")
		return 0, false
	}
	return id, true
}

func (s *Server) internal(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	writeErr(w, http.StatusInternalServerError, "internal error")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Debug("write response", "err", err) // client went away
	}
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

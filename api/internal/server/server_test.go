package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/baptistecdr/debridge/internal/auth"
	"github.com/baptistecdr/debridge/internal/engine"
	"github.com/baptistecdr/debridge/internal/metrics"
	"github.com/baptistecdr/debridge/internal/store"
)

type fakeEngine struct {
	wakes     int
	status    engine.Status
	downloads map[string]engine.Downloads // by first GID
}

func (f *fakeEngine) Wake()                 { f.wakes++ }
func (f *fakeEngine) Status() engine.Status { return f.status }
func (f *fakeEngine) Downloads(gids []string) *engine.Downloads {
	d, ok := f.downloads[gids[0]]
	if !ok {
		return nil
	}
	d.Files = len(gids)
	return &d
}

type deny struct{}

func (deny) Authenticate(*http.Request) (auth.User, error) { return auth.User{}, errors.New("no") }

const hash = "0123456789abcdef0123456789abcdef01234567"

var csrfHdr = map[string]string{"X-Requested-With": "debridge"}

func setup(t *testing.T, a auth.Authenticator) (http.Handler, *store.Store, *fakeEngine) {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	eng := &fakeEngine{}
	static := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ui") })
	h := New(s, eng, a, Info{Version: "1.2.3", MaxRetries: 5, RetentionDays: 7, PollSeconds: 30}, nil, static, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return h, s, eng
}

func do(t *testing.T, h http.Handler, method, path string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	if body == nil {
		body = http.NoBody
	}
	r := httptest.NewRequestWithContext(t.Context(), method, path, body)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestAuthAndCSRF(t *testing.T) {
	h, _, _ := setup(t, deny{})
	for _, p := range []string{"/api/me", "/api/items", "/api/status"} {
		if rec := do(t, h, "GET", p, nil, nil); rec.Code != 401 {
			t.Errorf("GET %s without auth = %d, want 401", p, rec.Code)
		}
	}
	if rec := do(t, h, "GET", "/healthz", nil, nil); rec.Code != 200 {
		t.Errorf("healthz = %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/", nil, nil); rec.Body.String() != "ui" {
		t.Error("static UI should be served")
	}

	h, _, _ = setup(t, auth.None{})
	for _, p := range []string{"/api/items/1", "/api/items/retry-failed"} {
		method := "POST"
		if p == "/api/items/1" {
			method = "DELETE"
		}
		if rec := do(t, h, method, p, nil, nil); rec.Code != 403 {
			t.Errorf("%s %s without CSRF header = %d, want 403", method, p, rec.Code)
		}
	}
	if rec := do(t, h, "DELETE", "/api/items/1", nil, csrfHdr); rec.Code != 404 {
		t.Errorf("DELETE unknown = %d, want 404", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h, _, _ := setup(t, auth.None{})
	for _, p := range []string{"/", "/api/items", "/healthz"} {
		rec := do(t, h, "GET", p, nil, nil)
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "default-src 'self'") {
			t.Errorf("%s: CSP = %q", p, csp)
		}
		for k, want := range map[string]string{"X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer"} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", p, k, got, want)
			}
		}
	}
	if cc := do(t, h, "GET", "/api/items", nil, nil).Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("API Cache-Control = %q", cc)
	}
}

func upload(t *testing.T, h http.Handler, links string, files map[string]string) (*httptest.ResponseRecorder, []Result) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("links", links)
	for name, content := range files {
		fw, _ := mw.CreateFormFile("files", name)
		_, _ = io.WriteString(fw, content)
	}
	_ = mw.Close()
	headers := map[string]string{"Content-Type": mw.FormDataContentType(), "X-Requested-With": "debridge"}
	rec := do(t, h, "POST", "/api/items", &buf, headers)
	var out struct {
		Results []Result `json:"results"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out.Results
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

func TestAddListRetryDelete(t *testing.T) {
	h, s, eng := setup(t, auth.None{})

	rec, res := upload(t, h,
		"magnet:?xt=urn:btih:"+hash+"&dn=Show\nhttps://host.example/f.zip\nnonsense",
		map[string]string{"a.torrent": "d4:infod4:name1:aee", "bad.torrent": "nope"})
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	count := map[string]int{}
	for _, r := range res {
		count[r.Status]++
	}
	if count["queued"] != 3 || count["rejected"] != 2 || len(res) != 5 {
		t.Fatalf("results = %+v", res)
	}
	if eng.wakes != 1 {
		t.Errorf("engine woken %d times, want 1", eng.wakes)
	}

	_, res = upload(t, h, "magnet:?xt=urn:btih:"+strings.ToUpper(hash), nil)
	if len(res) != 1 || res[0].Status != "duplicate" {
		t.Fatalf("duplicate not detected: %+v", res)
	}

	rec = do(t, h, "GET", "/api/items", nil, nil)
	var items []store.Item
	_ = json.Unmarshal(rec.Body.Bytes(), &items)
	if len(items) != 3 {
		t.Fatalf("listed %d items, want 3: %s", len(items), rec.Body)
	}
	if strings.Contains(rec.Body.String(), "d4:infod4") {
		t.Error("torrent contents must never be sent to the UI")
	}

	first := items[0].ID
	if rec := do(t, h, "POST", "/api/items/"+id(first)+"/retry", nil, csrfHdr); rec.Code != 409 {
		t.Errorf("retry on a pending item = %d, want 409", rec.Code)
	}
	it, _ := s.Get(t.Context(), first)
	it.State, it.Attempts, it.LastError = store.StateFailed, 5, "boom"
	_ = s.Save(t.Context(), &it, 1)
	before := eng.wakes
	if rec := do(t, h, "POST", "/api/items/"+id(first)+"/retry", nil, csrfHdr); rec.Code != 204 {
		t.Errorf("retry on a failed item = %d, want 204", rec.Code)
	}
	if got, _ := s.Get(t.Context(), first); got.State != store.StatePending || got.Attempts != 0 {
		t.Errorf("after retry: %+v", got)
	}
	if eng.wakes != before+1 {
		t.Error("retry should wake the engine")
	}

	if rec := do(t, h, "DELETE", "/api/items/"+id(first), nil, csrfHdr); rec.Code != 204 {
		t.Errorf("delete = %d", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/items/999/retry", nil, csrfHdr); rec.Code != 404 {
		t.Errorf("retry unknown = %d", rec.Code)
	}
}

func TestRetryFailed(t *testing.T) {
	h, s, eng := setup(t, auth.None{})
	for _, k := range []string{"a", "b"} {
		it := store.Item{Kind: "link", Source: k, Key: k}
		_ = s.Create(context.Background(), &it, 0)
		it.State, it.FinishedAt = store.StateFailed, 1
		_ = s.Save(context.Background(), &it, 1)
	}
	rec := do(t, h, "POST", "/api/items/retry-failed", nil, csrfHdr)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"relaunched":2`) || eng.wakes != 1 {
		t.Fatalf("retry-failed = %d %s (wakes %d)", rec.Code, rec.Body, eng.wakes)
	}
}

func TestRetryWhenTheKeyIsQueuedAgain(t *testing.T) {
	h, s, eng := setup(t, auth.None{})
	old := store.Item{Kind: "link", Source: "l", Key: "link:l"}
	_ = s.Create(context.Background(), &old, 0)
	old.State, old.FinishedAt = store.StateFailed, 1
	_ = s.Save(context.Background(), &old, 1)
	again := store.Item{Kind: "link", Source: "l", Key: "link:l"}
	_ = s.Create(context.Background(), &again, 2)

	rec := do(t, h, "POST", "/api/items/"+id(old.ID)+"/retry", nil, csrfHdr)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "already queued") {
		t.Errorf("retry while the key is pending = %d %s, want 409", rec.Code, rec.Body)
	}
	rec = do(t, h, "POST", "/api/items/retry-failed", nil, csrfHdr)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"relaunched":0`) || eng.wakes != 0 {
		t.Errorf("retry-failed = %d %s (wakes %d), want nothing relaunched", rec.Code, rec.Body, eng.wakes)
	}
}

func TestResend(t *testing.T) {
	h, s, eng := setup(t, auth.None{})
	it := store.Item{Kind: "link", Source: "l", Key: "link:l"}
	_ = s.Create(context.Background(), &it, 0)

	if rec := do(t, h, "POST", "/api/items/"+id(it.ID)+"/resend", nil, csrfHdr); rec.Code != 409 {
		t.Errorf("resend on a pending item = %d, want 409", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/items/"+id(it.ID)+"/resend", nil, nil); rec.Code != 403 {
		t.Errorf("resend without the CSRF header = %d, want 403", rec.Code)
	}
	it.State, it.FinishedAt = store.StateDone, 1
	_ = s.Save(context.Background(), &it, 1)
	_ = s.MarkSent(context.Background(), it.ID, "l", "")

	if rec := do(t, h, "POST", "/api/items/"+id(it.ID)+"/resend", nil, csrfHdr); rec.Code != 204 {
		t.Fatalf("resend on a done item = %d %s, want 204", rec.Code, rec.Body)
	}
	if got, _ := s.Get(context.Background(), it.ID); got.State != store.StatePending || got.FilesSent != 0 {
		t.Errorf("after resend: %+v", got)
	}
	if eng.wakes != 1 {
		t.Errorf("engine woken %d times, want 1", eng.wakes)
	}
	if rec := do(t, h, "POST", "/api/items/999/resend", nil, csrfHdr); rec.Code != 404 {
		t.Errorf("resend unknown = %d", rec.Code)
	}
}

func TestMe(t *testing.T) {
	h, _, _ := setup(t, auth.None{})
	var me map[string]any
	_ = json.Unmarshal(do(t, h, "GET", "/api/me", nil, nil).Body.Bytes(), &me)
	if me["email"] != "dev@localhost" || me["version"] != "1.2.3" || me["maxRetries"] != float64(5) {
		t.Fatalf("/api/me = %v", me)
	}
}

func TestStatus(t *testing.T) {
	h, _, eng := setup(t, auth.None{})
	if body := do(t, h, "GET", "/api/status", nil, nil).Body.String(); strings.TrimSpace(body) != "{}" {
		t.Errorf("healthy status = %s", body)
	}
	eng.status = engine.Status{Outage: "aria2 unavailable", PausedUntil: time.Unix(100, 0).UTC()}
	if body := do(t, h, "GET", "/api/status", nil, nil).Body.String(); !strings.Contains(body, "aria2 unavailable") || !strings.Contains(body, "pausedUntil") {
		t.Errorf("outage status = %s", body)
	}
}

func TestAddLimits(t *testing.T) {
	h, _, _ := setup(t, auth.None{})
	if rec, _ := upload(t, h, "  ", nil); rec.Code != 400 {
		t.Errorf("empty submission = %d, want 400", rec.Code)
	}
	many := strings.Repeat("https://h.example/x ", maxEntries+1)
	if rec, _ := upload(t, h, many, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "too many") {
		t.Errorf("too many entries = %d %s", rec.Code, rec.Body)
	}
	huge := strings.Repeat("a", maxLinksText+1)
	if rec, _ := upload(t, h, huge, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "too large") {
		t.Errorf("huge links text = %d %s", rec.Code, rec.Body)
	}
	rec := do(t, h, "POST", "/api/items", strings.NewReader(`{"links":"magnet:?xt=urn:btih:`+hash+`"}`),
		map[string]string{"Content-Type": "application/json", "X-Requested-With": "debridge"})
	if rec.Code != 200 {
		t.Errorf("JSON submission = %d: %s", rec.Code, rec.Body)
	}
}

// An upload slower than the server's WriteTimeout must still get its answer:
// the items are created, so a lost response would make the user resubmit.
func TestSlowUploadStillGetsAnAnswer(t *testing.T) {
	h, _, _ := setup(t, auth.None{})
	ts := httptest.NewUnstartedServer(h)
	ts.Config.WriteTimeout = 100 * time.Millisecond
	ts.Start()
	defer ts.Close()

	body, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, `{"links": "magnet:?xt=urn:btih:`)
		time.Sleep(300 * time.Millisecond) // well past WriteTimeout
		_, _ = io.WriteString(pw, hash+`"}`)
		_ = pw.Close()
	}()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/api/items", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "debridge")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestMetrics(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	m := metrics.New()
	h := New(s, &fakeEngine{}, auth.None{}, Info{}, m, http.NotFoundHandler(), slog.New(slog.NewTextHandler(io.Discard, nil)))

	upload(t, h, "magnet:?xt=urn:btih:"+hash+"\nmagnet:?xt=urn:btih:"+hash+"\nnonsense", nil)
	for result, want := range map[string]float64{"queued": 1, "duplicate": 1, "rejected": 1} {
		if got := testutil.ToFloat64(m.Submissions.WithLabelValues(result)); got != want {
			t.Errorf("submissions{%s} = %v, want %v", result, got, want)
		}
	}
	if got := testutil.ToFloat64(m.ItemsAdded.WithLabelValues("magnet")); got != 1 {
		t.Errorf("added = %v", got)
	}
	if rec := do(t, h, "DELETE", "/api/items/1", nil, csrfHdr); rec.Code != 204 {
		t.Fatalf("delete = %d", rec.Code)
	}
	if got := testutil.ToFloat64(m.ItemsDeleted.WithLabelValues("user")); got != 1 {
		t.Errorf("deleted = %v", got)
	}
	if rec := do(t, h, "GET", "/metrics", nil, nil); rec.Code == 200 {
		t.Error("the API listener must not serve the metrics")
	}
}

func TestListShowsAria2Downloads(t *testing.T) {
	h, s, eng := setup(t, auth.None{})
	sent := store.Item{Kind: "link", Source: "a", Key: "a"}
	old := store.Item{Kind: "link", Source: "b", Key: "b"}
	for _, it := range []*store.Item{&sent, &old} {
		if err := s.Create(t.Context(), it, 1); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.MarkSent(t.Context(), sent.ID, "a", "g1")
	_ = s.MarkSent(t.Context(), old.ID, "b", "") // sent before GIDs were recorded
	eng.downloads = map[string]engine.Downloads{"g1": {State: engine.DownloadActive, TotalBytes: 10}}

	rec := do(t, h, "GET", "/api/items", nil, nil)
	var items []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	byID := map[float64]map[string]any{}
	for _, it := range items {
		byID[it["id"].(float64)] = it
	}
	d, ok := byID[float64(sent.ID)]["aria2"].(map[string]any)
	if !ok || d["state"] != "downloading" || d["totalBytes"] != float64(10) || d["files"] != float64(1) {
		t.Fatalf("aria2 = %v", byID[float64(sent.ID)]["aria2"])
	}
	if _, ok := byID[float64(old.ID)]["aria2"]; ok {
		t.Fatalf("aria2 state for an item without GIDs: %v", byID[float64(old.ID)])
	}
	if byID[float64(sent.ID)]["name"] == nil || byID[float64(sent.ID)]["state"] != "pending" {
		t.Fatalf("item fields lost: %v", byID[float64(sent.ID)])
	}
}

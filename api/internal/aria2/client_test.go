package aria2

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type outage interface{ Outage() bool }

func isOutage(err error) bool {
	o, ok := err.(outage)
	return ok && o.Outage()
}

func TestAddURI(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, `{"id":"debridge","jsonrpc":"2.0","result":"gid1"}`)
	}))
	defer srv.Close()

	gid, err := New(srv.URL, "s3cret").AddURI(t.Context(), "https://x/f", map[string]string{"out": "f"})
	if err != nil || gid != "gid1" {
		t.Fatalf("gid=%q err=%v", gid, err)
	}
	params, _ := got["params"].([]any)
	if got["method"] != "aria2.addUri" || len(params) != 3 || params[0] != "token:s3cret" {
		t.Fatalf("request = %v", got)
	}
}

func TestErrorKinds(t *testing.T) {
	answer := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		}))
	}
	tests := []struct {
		name   string
		url    func(t *testing.T) string
		outage bool
	}{
		{"unreachable", func(*testing.T) string { return "http://127.0.0.1:1/jsonrpc" }, true},
		{"not JSON", func(t *testing.T) string { s := answer("<html>"); t.Cleanup(s.Close); return s.URL }, true},
		{"wrong secret", func(t *testing.T) string {
			s := answer(`{"error":{"code":1,"message":"Unauthorized"}}`)
			t.Cleanup(s.Close)
			return s.URL
		}, true},
		{"rejected download", func(t *testing.T) string {
			s := answer(`{"error":{"code":1,"message":"Invalid URI"}}`)
			t.Cleanup(s.Close)
			return s.URL
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.url(t), "").AddURI(t.Context(), "https://x/f", nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if isOutage(err) != tc.outage {
				t.Fatalf("outage = %v, want %v (%v)", isOutage(err), tc.outage, err)
			}
		})
	}
}

func TestListDownloads(t *testing.T) {
	var reqs []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		reqs = append(reqs, req)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"debridge","result":[{"gid":"g","status":"active",
			"totalLength":"1000","completedLength":"250","downloadSpeed":"","errorCode":"0"}]}`)
	}))
	defer srv.Close()
	c := New(srv.URL, "s")
	active, err := c.Active(t.Context())
	if err != nil || len(active) != 1 {
		t.Fatalf("active=%v err=%v", active, err)
	}
	if d := active[0]; d.GID != "g" || d.Status != "active" || d.TotalLength != 1000 || d.CompletedLength != 250 || d.DownloadSpeed != 0 {
		t.Fatalf("download = %+v", d)
	}
	if _, err := c.Waiting(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stopped(t.Context(), 20); err != nil {
		t.Fatal(err)
	}
	for i, want := range []struct {
		method string
		params int // token, offset, num, keys
	}{{"aria2.tellActive", 2}, {"aria2.tellWaiting", 4}, {"aria2.tellStopped", 4}} {
		params, _ := reqs[i]["params"].([]any)
		if reqs[i]["method"] != want.method || len(params) != want.params || params[0] != "token:s" {
			t.Errorf("request %d = %v", i, reqs[i])
		}
	}
}

func TestIntParsing(t *testing.T) {
	var n Int
	if err := json.Unmarshal([]byte(`"12x"`), &n); err == nil {
		t.Fatal("accepted a non-number")
	}
	if err := json.Unmarshal([]byte(`42`), &n); err != nil || n != 42 {
		t.Fatalf("plain number: %v %v", n, err)
	}
	if err := json.Unmarshal([]byte(`""`), &n); err != nil || n != 0 {
		t.Fatalf("empty string: %v %v", n, err)
	}
}

// A real aria2 1.37 answer for a download the server refused with HTTP 429.
const stoppedAnswer = `{"id":1,"jsonrpc":"2.0","result":[{"dir":"\/downloads\/Show","errorCode":"22",` +
	`"errorMessage":"The response status is not successful. status=429","files":[{"completedLength":"0",` +
	`"index":"1","length":"0","path":"\/downloads\/Show\/S01.mkv","selected":"true",` +
	`"uris":[{"status":"used","uri":"http:\/\/127.0.0.1:18429\/f"}]}],"gid":"803ac54e396e0b14","status":"error"},` +
	`{"gid":"2","status":"complete","dir":"\/downloads","files":[]}]}`

func TestStopped(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, stoppedAnswer)
	}))
	defer srv.Close()

	ds, err := New(srv.URL, "s").Stopped(t.Context(), 1000)
	if err != nil || len(ds) != 2 {
		t.Fatalf("ds=%v err=%v", ds, err)
	}
	if got["method"] != "aria2.tellStopped" {
		t.Fatalf("request = %v", got)
	}
	d := ds[0]
	if !d.RateLimited() || ds[1].RateLimited() {
		t.Fatalf("RateLimited = %v, %v", d.RateLimited(), ds[1].RateLimited())
	}
	if d.GID != "803ac54e396e0b14" || d.Dir != "/downloads/Show" || d.Files[0].Path != "/downloads/Show/S01.mkv" ||
		d.Files[0].URIs[0].URI != "http://127.0.0.1:18429/f" {
		t.Fatalf("download = %+v", d)
	}
}

func TestRemoveResult(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		_, _ = io.WriteString(w, `{"id":1,"jsonrpc":"2.0","result":"OK"}`)
	}))
	defer srv.Close()
	if err := New(srv.URL, "").RemoveResult(t.Context(), "g1"); err != nil {
		t.Fatal(err)
	}
	if params, _ := got["params"].([]any); got["method"] != "aria2.removeDownloadResult" || len(params) != 1 || params[0] != "g1" {
		t.Fatalf("request = %v", got)
	}
}

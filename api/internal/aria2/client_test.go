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

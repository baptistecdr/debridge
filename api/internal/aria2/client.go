// Package aria2 is a minimal aria2 JSON-RPC client.
package aria2

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	url    string
	secret string
	http   *http.Client
}

func New(url, secret string) *Client {
	return &Client{url: url, secret: secret, http: &http.Client{Timeout: 15 * time.Second}}
}

// UnavailableError means aria2 could not be reached or did not answer
// properly. It is not the fault of the download being added.
type UnavailableError struct{ Err error }

func (e *UnavailableError) Error() string { return "aria2 unavailable: " + e.Err.Error() }
func (e *UnavailableError) Unwrap() error { return e.Err }

// Outage marks the error as affecting every download, not just this one.
func (*UnavailableError) Outage() bool { return true }

// RPCError is an error answered by aria2 for this call.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("aria2: %s (code %d)", e.Message, e.Code) }

// Outage is true for a wrong RPC secret: no download can succeed until the
// configuration is fixed.
func (e *RPCError) Outage() bool { return strings.EqualFold(e.Message, "Unauthorized") }

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

// AddURI queues one download and returns its GID. opts are aria2 options
// such as "dir" and "out".
func (c *Client) AddURI(ctx context.Context, uri string, opts map[string]string) (string, error) {
	params := []any{[]string{uri}}
	if len(opts) > 0 {
		params = append(params, opts)
	}
	var gid string
	err := c.call(ctx, "aria2.addUri", params, &gid)
	return gid, err
}

// Download is the state of one download, as aria2.tellStatus reports it.
type Download struct {
	GID string `json:"gid"`
	// Status is active, waiting or paused for a download that is not
	// finished, and complete, error or removed for a stopped one.
	Status          string `json:"status"`
	TotalLength     Int    `json:"totalLength"`
	CompletedLength Int    `json:"completedLength"`
	DownloadSpeed   Int    `json:"downloadSpeed"`
	ErrorCode       string `json:"errorCode"`
	ErrorMessage    string `json:"errorMessage"`
	Dir             string `json:"dir"`
	Files           []File `json:"files"`
}

// Int is a number aria2 sends as a decimal string.
type Int int64

func (n *Int) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return json.Unmarshal(b, (*int64)(n)) // tolerate a plain number
	}
	if s == "" {
		*n = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return err
	}
	*n = Int(v)
	return nil
}

type File struct {
	Path string `json:"path"`
	URIs []URI  `json:"uris"`
}

type URI struct {
	URI string `json:"uri"`
}

// RateLimited reports whether the download failed because the server
// answered HTTP 429. aria2 never retries those itself.
func (d *Download) RateLimited() bool {
	return d.Status == "error" && strings.Contains(d.ErrorMessage, "status=429")
}

var statusKeys = []string{"gid", "status", "totalLength", "completedLength", "downloadSpeed", "errorCode", "errorMessage", "dir", "files"}

// Active lists the downloads aria2 is downloading now.
func (c *Client) Active(ctx context.Context) ([]Download, error) {
	var out []Download
	err := c.call(ctx, "aria2.tellActive", []any{statusKeys}, &out)
	return out, err
}

// Waiting lists up to num queued or paused downloads, in queue order.
func (c *Client) Waiting(ctx context.Context, num int) ([]Download, error) {
	var out []Download
	err := c.call(ctx, "aria2.tellWaiting", []any{0, num, statusKeys}, &out)
	return out, err
}

// Stopped lists up to num finished, failed or removed downloads, oldest first.
func (c *Client) Stopped(ctx context.Context, num int) ([]Download, error) {
	var out []Download
	err := c.call(ctx, "aria2.tellStopped", []any{0, num, statusKeys}, &out)
	return out, err
}

// RemoveResult forgets a stopped download.
func (c *Client) RemoveResult(ctx context.Context, gid string) error {
	var ok string
	return c.call(ctx, "aria2.removeDownloadResult", []any{gid}, &ok)
}

func (c *Client) call(ctx context.Context, method string, params []any, out any) error {
	if c.secret != "" {
		params = append([]any{"token:" + c.secret}, params...)
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "debridge", "method": method, "params": params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return &UnavailableError{err}
	}
	defer resp.Body.Close()
	var r rpcResponse
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return &UnavailableError{fmt.Errorf("invalid response (HTTP %d): %w", resp.StatusCode, err)}
	}
	if r.Error != nil {
		return r.Error
	}
	return json.Unmarshal(r.Result, out)
}

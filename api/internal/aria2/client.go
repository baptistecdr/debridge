// Package aria2 is a minimal aria2 JSON-RPC client.
package aria2

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

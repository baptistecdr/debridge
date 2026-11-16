package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

// healthcheckTimeout bounds the whole probe, below Docker's usual 10 s timeout.
const healthcheckTimeout = 5 * time.Second

// healthcheck asks the running instance for GET /healthz and returns nil on
// 200. It is for Docker's HEALTHCHECK: the image is distroless (no shell, no
// curl), so the binary probes itself. It reads DEBRIDGE_LISTEN only, so that
// it needs none of the variables the server requires, and starts nothing.
func healthcheck(ctx context.Context) error {
	listen := os.Getenv("DEBRIDGE_LISTEN")
	if listen == "" {
		listen = ":8080"
	}
	url, err := healthURL(listen)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, healthcheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody) //nolint:gosec // G704: the instance's own listen address, set by the operator
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: same URL as above
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return nil
}

// healthURL turns the server's listen address into the /healthz URL to call
// from the same host: a wildcard or empty host is reached on the loopback.
func healthURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("DEBRIDGE_LISTEN %q: %w", listen, err)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}

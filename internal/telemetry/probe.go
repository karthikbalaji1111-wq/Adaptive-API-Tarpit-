package telemetry

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// Probe asks this service's own admin server whether it is live, or with
// "ready" as the first argument whether it is ready, and returns an exit
// code: 0 if so, 1 if not, 2 for a bad argument. The images have no shell
// or curl, so a platform that checks health by running a command, such as
// Docker or ECS, runs the binary itself, as in "/app healthcheck ready".
func Probe(adminAddr string, args []string, stderr io.Writer) int {
	path := "/healthz"
	if len(args) > 0 {
		switch args[0] {
		case "live":
		case "ready":
			path = "/readyz"
		default:
			fmt.Fprintf(stderr, "unknown check %q, want live or ready\n", args[0])
			return 2
		}
	}
	u, err := localURL(adminAddr, path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	// The admin server is on this machine, so never go through a proxy.
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		fmt.Fprintf(stderr, "%s: %s %s\n", path, resp.Status, bytes.TrimSpace(body))
		return 1
	}
	return 0
}

// localURL turns a listen address such as ":9090" into a URL on this
// machine.
func localURL(addr, path string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("admin address %q: %w", addr, err)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return (&url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: path}).String(), nil
}

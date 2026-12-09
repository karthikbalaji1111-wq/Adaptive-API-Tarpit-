package policysync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// LoadFile reads a configuration file and compiles it. The file may hold
// a full bundle with a "tenants" list, or a single policy. A single policy
// becomes a one tenant bundle that forwards every host to upstream.
// Proxies use this to start with a known configuration before the control
// plane answers, or to run with no control plane at all.
func LoadFile(path, upstream string) (*bundle.Runtime, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the path comes from the operator's own config
	if err != nil {
		return nil, fmt.Errorf("read config file: %w", err)
	}
	b, err := parseConfig(data, upstream)
	if err != nil {
		return nil, fmt.Errorf("config file %s: %w", path, err)
	}
	return bundle.Compile(b)
}

func parseConfig(data []byte, upstream string) (*bundle.Bundle, error) {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, err
	}
	if _, ok := probe["tenants"]; ok {
		return decodeBundle(data)
	}
	if upstream == "" {
		return nil, errors.New("a single policy file needs an upstream URL")
	}
	p, err := policy.Parse(data)
	if err != nil {
		return nil, err
	}
	return bundle.Single(p, upstream), nil
}

func decodeBundle(data []byte) (*bundle.Bundle, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var b bundle.Bundle
	if err := dec.Decode(&b); err != nil {
		return nil, fmt.Errorf("decode bundle: %w", err)
	}
	return &b, b.Validate()
}

// maxBundleBytes caps the bundle a proxy accepts. Each tenant's policy may
// be up to 1 MiB, so a bundle for many tenants is far larger than any one
// policy; the cap only guards against a runaway answer.
const maxBundleBytes = 64 << 20

// Client keeps a Holder in step with the control plane.
type Client struct {
	baseURL *url.URL
	token   string
	holder  *Holder
	http    *http.Client
	log     *slog.Logger

	// wait is how long each long poll asks the server to hold on.
	wait time.Duration

	// synced is set once the control plane has answered a poll.
	synced atomic.Bool

	// onRejected is called when a bundle arrives but cannot be used.
	onRejected func()
}

// NewClient returns a client for the control plane at baseURL.
func NewClient(baseURL, token string, holder *Holder, log *slog.Logger) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("control plane url %q is not valid", baseURL)
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	wait := 30 * time.Second
	return &Client{
		baseURL: u,
		token:   token,
		holder:  holder,
		log:     log,
		wait:    wait,
		// The timeout must be longer than the long poll itself.
		http: &http.Client{Timeout: wait + 10*time.Second},
	}, nil
}

// Run watches for new policies until ctx is cancelled. On errors it backs
// off with jitter, so a control plane restart does not get hit by every
// proxy at the same instant. While the control plane is away, the proxy
// keeps using the last good policy.
func (c *Client) Run(ctx context.Context) {
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		err := c.pollOnce(ctx)
		if err == nil {
			c.synced.Store(true)
			backoff = 500 * time.Millisecond
			continue
		}
		if ctx.Err() != nil {
			return
		}
		sleep := backoff/2 + rand.N(backoff/2+1) //nolint:gosec // jitter does not need a secure source
		c.log.Warn("policy sync failed", "err", err, "retry_in", sleep)
		select {
		case <-ctx.Done():
			return
		case <-time.After(sleep):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// OnRejected sets a function called each time the control plane sends a
// bundle this proxy cannot use, such as one with a policy field an older
// proxy does not know. Call it before Run.
func (c *Client) OnRejected(f func()) { c.onRejected = f }

// Synced reports whether the control plane has answered at least once,
// so the proxy is running the configuration it was given rather than
// whatever it started with. It stays true through later outages, when
// the last good configuration is still the right one to serve.
func (c *Client) Synced() bool { return c.synced.Load() }

func (c *Client) rejected() {
	if c.onRejected != nil {
		c.onRejected()
	}
}

// pollOnce makes one long poll and applies whatever comes back.
func (c *Client) pollOnce(ctx context.Context) error {
	after := c.holder.Current().Version()

	u := c.baseURL.JoinPath("/v1/bundle/watch")
	q := url.Values{}
	q.Set("after", strconv.FormatInt(after, 10))
	q.Set("timeout", c.wait.String())
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusOK:
	default:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("control plane answered %s", resp.Status)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBundleBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxBundleBytes {
		c.rejected()
		return fmt.Errorf("received bundle is larger than %d bytes", maxBundleBytes)
	}
	b, err := decodeBundle(body)
	if err != nil {
		// The control plane validates too, so this means a version skew
		// between the two. Keep the old bundle rather than run a bad one.
		c.rejected()
		return fmt.Errorf("received bundle is invalid: %w", err)
	}
	rt, err := bundle.Compile(b)
	if err != nil {
		c.rejected()
		return fmt.Errorf("received bundle is invalid: %w", err)
	}
	if b.Version <= after {
		return errors.New("control plane sent an older bundle")
	}
	if c.holder.Swap(rt) {
		c.log.Info("configuration updated", "version", b.Version, "tenants", rt.Tenants())
	}
	return nil
}

package policysync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// LoadFile reads and compiles a policy from disk. Proxies use it to start
// with a known policy before the control plane answers, or to run with no
// control plane at all.
func LoadFile(path string) (*policy.Engine, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the path comes from the operator's own config
	if err != nil {
		return nil, fmt.Errorf("read policy file: %w", err)
	}
	p, err := policy.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("policy file %s: %w", path, err)
	}
	return policy.Compile(p)
}

// Client keeps a Holder in step with the control plane.
type Client struct {
	baseURL *url.URL
	token   string
	holder  *Holder
	http    *http.Client
	log     *slog.Logger

	// wait is how long each long poll asks the server to hold on.
	wait time.Duration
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

// pollOnce makes one long poll and applies whatever comes back.
func (c *Client) pollOnce(ctx context.Context) error {
	after := c.holder.Current().Version()

	u := c.baseURL.JoinPath("/v1/policy/watch")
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

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	p, err := policy.Parse(body)
	if err != nil {
		// The control plane validates too, so this means a version skew
		// between the two. Keep the old policy rather than run a bad one.
		return fmt.Errorf("received policy is invalid: %w", err)
	}
	engine, err := policy.Compile(p)
	if err != nil {
		return err
	}
	if p.Version <= after {
		return errors.New("control plane sent an older policy")
	}
	if c.holder.Swap(engine) {
		c.log.Info("policy updated", "version", p.Version, "rules", len(p.Rules))
	}
	return nil
}

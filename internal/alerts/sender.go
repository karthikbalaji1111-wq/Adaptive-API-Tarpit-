package alerts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"syscall"
	"time"
)

// Message is the JSON body of one delivery.
type Message struct {
	ID     string    `json:"id"`
	Type   string    `json:"type"`
	Tenant string    `json:"tenant"`
	At     time.Time `json:"at"`
	Data   any       `json:"data"`
	// URL opens the matching dashboard page. It is set when the sender
	// knows where the dashboard lives.
	URL string `json:"url,omitempty"`
}

// Result says how one delivery went.
type Result struct {
	Status   int           // last HTTP status, 0 if none came back
	Attempts int           // tries made
	Err      string        // why it failed, empty on success
	Took     time.Duration // total time, retries included
}

// OK reports whether the receiver accepted the message.
func (r Result) OK() bool { return r.Err == "" }

// ErrBlockedAddress means a webhook pointed at an address the sender will
// not reach, such as one inside the cluster.
var ErrBlockedAddress = errors.New("alerts: address is not allowed")

// SenderConfig controls NewSender.
type SenderConfig struct {
	// Timeout caps each attempt. Default 5s.
	Timeout time.Duration
	// Attempts is how many tries a delivery gets. Default 3.
	Attempts int
	// Backoff is the wait before the second try. It doubles after that.
	// Default 1s.
	Backoff time.Duration
	// AllowPrivate lets webhooks reach loopback and private addresses.
	// Leave it off in production: a tenant admin could otherwise use a
	// webhook to probe services inside the network.
	AllowPrivate bool
	// UserAgent is sent with every delivery.
	UserAgent string
	// DashboardURL is where people open the dashboard, such as
	// https://tarpit.example.com. When set, each message links to the
	// page about what it reports.
	DashboardURL string
}

// Sender posts messages to webhooks.
type Sender struct {
	cfg    SenderConfig
	client *http.Client
}

// NewSender builds a sender with its own HTTP client.
func NewSender(cfg SenderConfig) *Sender {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.Attempts <= 0 {
		cfg.Attempts = 3
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = time.Second
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "tarpit-alerts"
	}
	dialer := &net.Dialer{Timeout: cfg.Timeout}
	if !cfg.AllowPrivate {
		// The check runs on the address actually being dialled, after DNS,
		// so a name that resolves to a private address is caught too.
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !public(ap.Addr()) {
				return fmt.Errorf("%w: %s", ErrBlockedAddress, address)
			}
			return nil
		}
	}
	transport := &http.Transport{
		// No proxy: going through one would hide the real target from the
		// address check above.
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   cfg.Timeout,
		ResponseHeaderTimeout: cfg.Timeout,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &Sender{cfg: cfg, client: &http.Client{
		Transport: transport,
		Timeout:   cfg.Timeout,
		// A redirect could point anywhere, so it counts as an answer.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// public reports whether a is an ordinary internet address.
func public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsValid() && a.IsGlobalUnicast() && !a.IsPrivate() && !sharedSpace.Contains(a)
}

// sharedSpace is the carrier-grade NAT range, which IsPrivate leaves out
// but which is often used inside clouds.
var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

// Send signs msg and posts it to the webhook in the webhook's format,
// retrying on network errors, 429 and 5xx answers. It gives up early when
// ctx ends.
func (s *Sender) Send(ctx context.Context, h Webhook, msg Message) Result {
	start := time.Now()
	if msg.URL == "" {
		msg.URL = Link(s.cfg.DashboardURL, msg)
	}
	body, err := render(h.Format, msg)
	if err != nil {
		return Result{Err: err.Error()}
	}
	var res Result
	wait := s.cfg.Backoff
	for res.Attempts < s.cfg.Attempts {
		if res.Attempts > 0 {
			select {
			case <-ctx.Done():
				res.Err = ctx.Err().Error()
				res.Took = time.Since(start)
				return res
			case <-time.After(wait):
			}
			wait *= 2
		}
		res.Attempts++
		status, retry, err := s.post(ctx, h, msg, body)
		res.Status = status
		if err == nil {
			res.Err = ""
			break
		}
		res.Err = err.Error()
		if !retry {
			break
		}
	}
	res.Took = time.Since(start)
	return res
}

func (s *Sender) post(ctx context.Context, h Webhook, msg Message, body []byte) (status int, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", s.cfg.UserAgent)
	req.Header.Set("Tarpit-Event", msg.Type)
	req.Header.Set("Tarpit-Delivery", msg.ID)
	var old [][]byte
	if len(h.OldSecret) > 0 {
		old = append(old, h.OldSecret)
	}
	req.Header.Set(SignatureHeader, Sign(h.Secret, time.Now(), body, old...))
	resp, err := s.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, !errors.Is(err, ErrBlockedAddress), err
	}
	// Read a little so the connection can be reused, then drop the rest.
	_, _ = io.CopyN(io.Discard, resp.Body, 4<<10)
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp.StatusCode, false, nil
	}
	retry = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	return resp.StatusCode, retry, errors.New("receiver answered " + strconv.Itoa(resp.StatusCode))
}

// CheckURL says whether raw is fit to be a webhook. Plain HTTP is only
// allowed when allowInsecure is set, for local testing.
func CheckURL(raw string, allowInsecure bool) error {
	if len(raw) > 2048 {
		return errors.New("url is too long")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("url is not valid: %w", err)
	}
	secure := u.Scheme == "https" || (allowInsecure && u.Scheme == "http")
	switch {
	case !secure:
		return errors.New("url must use https")
	case u.Host == "" || u.Hostname() == "":
		return errors.New("url needs a host")
	case u.User != nil:
		return errors.New("url must not carry a user name or password")
	case u.Fragment != "":
		return errors.New("url must not have a fragment")
	}
	return nil
}

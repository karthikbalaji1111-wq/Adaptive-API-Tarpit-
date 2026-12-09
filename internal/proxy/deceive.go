package proxy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
)

type deceiveKey struct{}

// deceiveInfo travels with a request through the reverse proxy, so the
// response hook knows whose fake data to make.
type deceiveInfo struct {
	tenantID string
	clientID string
	// seedKey picks the fake values. It includes the tenant, so the same
	// client sees different fakes, and different canaries, on each API.
	seedKey string
	ip      string
	route   string
}

func withDeceive(ctx context.Context, info deceiveInfo) context.Context {
	return context.WithValue(ctx, deceiveKey{}, info)
}

// errDropped tells the reverse proxy to fail the request. We use it when
// we cannot fake a response, because passing the real one through would
// hand the real data to the client we are trying to fool.
var errDropped = errors.New("response withheld from deceived client")

// modifyResponse rewrites upstream answers for deceived clients, then
// trims answers that are held for the tarpit. Other responses pass
// through untouched.
func (p *Proxy) modifyResponse(resp *http.Response) error {
	if err := p.deceive(resp); err != nil {
		return err
	}
	capHeldBody(resp)
	return nil
}

// deceive replaces the body with fake data when the request was marked
// for deception.
func (p *Proxy) deceive(resp *http.Response) error {
	info, ok := resp.Request.Context().Value(deceiveKey{}).(deceiveInfo)
	if !ok {
		return nil
	}

	// Errors, redirects and empty answers carry no data worth protecting,
	// and faking them would look odd, so they go back as they are. Any
	// other success, such as 206 Partial Content, may hold real data we
	// cannot rewrite, so it is withheld, and so is a protocol switch such
	// as a WebSocket, which would stream real data.
	switch {
	case resp.StatusCode == http.StatusSwitchingProtocols:
		p.cfg.Metrics.deceived.WithLabelValues("dropped_unsupported").Inc()
		return errDropped
	case resp.StatusCode < 200 || resp.StatusCode >= 300 || resp.StatusCode == http.StatusNoContent:
		p.cfg.Metrics.deceived.WithLabelValues("passthrough_status").Inc()
		return nil
	case resp.StatusCode != http.StatusOK:
		p.cfg.Metrics.deceived.WithLabelValues("dropped_unsupported").Inc()
		return errDropped
	}
	if !isJSON(resp.Header.Get("Content-Type")) || resp.Header.Get("Content-Encoding") != "" {
		p.cfg.Metrics.deceived.WithLabelValues("dropped_unsupported").Inc()
		return errDropped
	}
	// A HEAD answer has no body, only headers that describe the real one.
	// Leave out those, so it matches the fake a GET would get.
	if resp.Request.Method == http.MethodHead {
		_ = resp.Body.Close()
		resp.Body = http.NoBody
		resp.ContentLength = -1
		resp.Header.Del("Content-Length")
		hideRealVersion(resp.Header)
		p.cfg.Metrics.deceived.WithLabelValues("head").Inc()
		return nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, p.cfg.MaxDeceiveBytes+1))
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	if int64(len(body)) > p.cfg.MaxDeceiveBytes {
		p.cfg.Metrics.deceived.WithLabelValues("dropped_too_large").Inc()
		return errDropped
	}

	res, err := p.cfg.Deceiver.Mutate(body, info.seedKey, info.route)
	if err != nil {
		p.cfg.Metrics.deceived.WithLabelValues("dropped_invalid_json").Inc()
		return errDropped
	}
	p.recordCanaries(resp.Request.Context(), info, res.Canaries)

	resp.Body = io.NopCloser(bytes.NewReader(res.Body))
	resp.ContentLength = int64(len(res.Body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(res.Body)))
	hideRealVersion(resp.Header)
	p.cfg.Metrics.deceived.WithLabelValues("rewritten").Inc()
	return nil
}

// realBodyHeaders identify or check the real body, so they would not
// match a fake one.
var realBodyHeaders = []string{"ETag", "Last-Modified", "Content-Digest", "Repr-Digest", "Digest", "Content-MD5"}

// hideRealVersion drops the headers that identify the real record and
// keeps the fake out of shared caches, where someone else could get it.
func hideRealVersion(h http.Header) {
	h.Set("Cache-Control", "private, no-store")
	for _, k := range realBodyHeaders {
		h.Del(k)
	}
}

// recordCanaries saves who received each canary. A failure here is logged
// but does not fail the request: the client should not notice anything.
func (p *Proxy) recordCanaries(ctx context.Context, info deceiveInfo, tokens []string) {
	if len(tokens) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 200*time.Millisecond)
	defer cancel()
	now := p.cfg.Now()
	for _, t := range tokens {
		err := p.cfg.Canaries.Record(ctx, deception.Sighting{
			Token:     t,
			TenantID:  info.tenantID,
			ClientID:  info.clientID,
			IP:        info.ip,
			Route:     info.route,
			FirstSeen: now,
		})
		if err != nil {
			p.cfg.Logger.Warn("could not record canary", "err", err)
		}
	}
}

func isJSON(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	return mt == "application/json" || (len(mt) > 5 && mt[len(mt)-5:] == "+json")
}

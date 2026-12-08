package config

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// CertReloader serves a TLS certificate from files on disk and picks up
// a new one when the files change, so a certificate renewed by
// cert-manager or certbot is used without a restart. If the new files do
// not load, the old certificate keeps being served.
type CertReloader struct {
	certFile, keyFile string

	cert atomic.Pointer[tls.Certificate]

	mu    sync.Mutex
	stamp [2]fileStamp
}

// fileStamp is enough to tell that a file was replaced.
type fileStamp struct {
	mod  time.Time
	size int64
}

// NewCertReloader loads the certificate now and fails if it cannot.
func NewCertReloader(certFile, keyFile string) (*CertReloader, error) {
	c := &CertReloader{certFile: certFile, keyFile: keyFile}
	if _, err := c.Reload(); err != nil {
		return nil, err
	}
	return c, nil
}

// GetCertificate fits tls.Config.GetCertificate.
func (c *CertReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return c.cert.Load(), nil
}

// NotAfter is when the certificate being served expires.
func (c *CertReloader) NotAfter() time.Time {
	return c.cert.Load().Leaf.NotAfter
}

// Reload loads the files again if either changed since the last load, and
// reports whether a new certificate is now being served.
func (c *CertReloader) Reload() (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stamp, err := stampFiles(c.certFile, c.keyFile)
	if err != nil {
		return false, err
	}
	if c.cert.Load() != nil && stamp == c.stamp {
		return false, nil
	}
	pair, err := tls.LoadX509KeyPair(c.certFile, c.keyFile)
	if err != nil {
		// A renewal may be half written, with a new certificate next to the
		// old key. The stamp is not saved, so the next check tries again.
		return false, fmt.Errorf("load TLS certificate: %w", err)
	}
	if pair.Leaf == nil {
		if pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0]); err != nil {
			return false, fmt.Errorf("parse TLS certificate: %w", err)
		}
	}
	c.cert.Store(&pair)
	c.stamp = stamp
	return true, nil
}

// Watch checks the files every interval until ctx ends.
func (c *CertReloader) Watch(ctx context.Context, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		changed, err := c.Reload()
		switch {
		case err != nil:
			log.Warn("TLS certificate reload failed, still serving the old one", "err", err)
		case changed:
			log.Info("TLS certificate reloaded", "expires", c.NotAfter())
		}
	}
}

func stampFiles(paths ...string) ([2]fileStamp, error) {
	var out [2]fileStamp
	for i, p := range paths {
		// Stat follows links, so a Kubernetes secret mount, which swaps a
		// link to a new folder, shows up as a change.
		fi, err := os.Stat(p)
		if err != nil {
			return out, fmt.Errorf("TLS certificate: %w", err)
		}
		out[i] = fileStamp{mod: fi.ModTime(), size: fi.Size()}
	}
	return out, nil
}

package config

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writePair writes a fresh self-signed certificate with the given serial
// and stamps both files with mod, so tests do not depend on clock steps.
func writePair(t *testing.T, dir string, serial int64, mod time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "tarpit.test"},
		DNSNames:     []string{"tarpit.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Duration(serial) * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "tls.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), mod)
	write(t, filepath.Join(dir, "tls.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), mod)
}

func write(t *testing.T, path string, data []byte, mod time.Time) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func serial(t *testing.T, c *CertReloader) int64 {
	t.Helper()
	cert, err := c.GetCertificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	return cert.Leaf.SerialNumber.Int64()
}

func TestCertReloader(t *testing.T) {
	dir := t.TempDir()
	crt, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	writePair(t, dir, 1, start)

	c, err := NewCertReloader(crt, key)
	if err != nil {
		t.Fatal(err)
	}
	if serial(t, c) != 1 || time.Until(c.NotAfter()) > 25*time.Hour {
		t.Fatalf("serial %d, expires %v", serial(t, c), c.NotAfter())
	}

	// Nothing changed, nothing loads.
	if changed, err := c.Reload(); changed || err != nil {
		t.Fatalf("unchanged reload = %v, %v", changed, err)
	}

	// A renewal is picked up.
	writePair(t, dir, 2, start.Add(time.Minute))
	if changed, err := c.Reload(); !changed || err != nil || serial(t, c) != 2 {
		t.Fatalf("renewal = %v, %v, serial %d", changed, err, serial(t, c))
	}

	// A broken renewal keeps the old certificate, and is tried again.
	write(t, crt, []byte("not a certificate"), start.Add(2*time.Minute))
	if _, err := c.Reload(); err == nil || serial(t, c) != 2 {
		t.Fatalf("broken renewal = %v, serial %d", err, serial(t, c))
	}
	if _, err := c.Reload(); err == nil {
		t.Fatal("a broken file was not tried again")
	}
	writePair(t, dir, 3, start.Add(3*time.Minute))
	if changed, err := c.Reload(); !changed || err != nil || serial(t, c) != 3 {
		t.Fatalf("fixed renewal = %v, %v, serial %d", changed, err, serial(t, c))
	}
}

func TestCertReloaderNeedsFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewCertReloader(filepath.Join(dir, "a"), filepath.Join(dir, "b")); err == nil {
		t.Fatal("missing files loaded")
	}
}

func TestCertWatchStops(t *testing.T) {
	dir := t.TempDir()
	writePair(t, dir, 1, time.Now())
	c, err := NewCertReloader(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Watch(ctx, time.Millisecond, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()
	writePair(t, dir, 4, time.Now().Add(time.Minute))
	deadline := time.Now().Add(5 * time.Second)
	for serial(t, c) != 4 {
		if time.Now().After(deadline) {
			t.Fatal("watch never reloaded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestUpstreamTLS(t *testing.T) {
	dir := t.TempDir()
	writePair(t, dir, 1, time.Now())
	crt, key := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")

	if cfg, certs, err := UpstreamTLS("", "", ""); cfg != nil || certs != nil || err != nil {
		t.Fatalf("nothing set = %v, %v, %v", cfg, certs, err)
	}
	if _, _, err := UpstreamTLS("", crt, ""); err == nil {
		t.Fatal("a certificate without a key was accepted")
	}
	if _, _, err := UpstreamTLS(key, "", ""); err == nil {
		t.Fatal("a key file was accepted as a CA")
	}

	// The self-signed certificate doubles as the CA and the client's own.
	cfg, certs, err := UpstreamTLS(crt, crt, key)
	if err != nil || certs == nil || cfg.RootCAs == nil {
		t.Fatalf("full config = %v, %v, %v", cfg, certs, err)
	}
	got, err := cfg.GetClientCertificate(nil)
	if err != nil || got.Leaf.SerialNumber.Int64() != 1 {
		t.Fatalf("client certificate = %v, %v", got, err)
	}
	leaf, _ := certs.GetCertificate(nil)
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: cfg.RootCAs, DNSName: "tarpit.test"}); err != nil {
		t.Fatalf("the CA file did not make the certificate trusted: %v", err)
	}
}

package config

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
)

// ClientTLS returns a TLS config for talking to a managed service such as
// ElastiCache or MSK, or nil when TLS is off. Certificates are checked
// against the system roots.
func ClientTLS(enabled bool) *tls.Config {
	if !enabled {
		return nil
	}
	return &tls.Config{MinVersion: tls.VersionTLS12}
}

// RootsWith returns the system roots plus every certificate in a PEM
// file, for servers signed by a private CA. Public servers still verify.
func RootsWith(caFile string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	raw, err := os.ReadFile(caFile) //nolint:gosec // The operator names this file.
	if err != nil {
		return nil, fmt.Errorf("CA file: %w", err)
	}
	if !pool.AppendCertsFromPEM(raw) {
		return nil, fmt.Errorf("CA file %s holds no PEM certificates", caFile)
	}
	return pool, nil
}

// UpstreamTLS builds the TLS config for calling an upstream that uses a
// private CA, asks for a client certificate, or both. It returns nil, nil
// when no file is set, so the system defaults apply. The client
// certificate is reloaded like a served one, so renewals need no restart.
func UpstreamTLS(caFile, certFile, keyFile string) (*tls.Config, *CertReloader, error) {
	if (certFile == "") != (keyFile == "") {
		return nil, nil, errors.New("a client certificate needs both its certificate and key files")
	}
	if caFile == "" && certFile == "" {
		return nil, nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pool, err := RootsWith(caFile)
		if err != nil {
			return nil, nil, err
		}
		cfg.RootCAs = pool
	}
	var certs *CertReloader
	if certFile != "" {
		var err error
		if certs, err = NewCertReloader(certFile, keyFile); err != nil {
			return nil, nil, err
		}
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return certs.GetCertificate(nil)
		}
	}
	return cfg, certs, nil
}

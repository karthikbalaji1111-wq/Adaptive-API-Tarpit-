package config

import "crypto/tls"

// ClientTLS returns a TLS config for talking to a managed service such as
// ElastiCache or MSK, or nil when TLS is off. Certificates are checked
// against the system roots.
func ClientTLS(enabled bool) *tls.Config {
	if !enabled {
		return nil
	}
	return &tls.Config{MinVersion: tls.VersionTLS12}
}

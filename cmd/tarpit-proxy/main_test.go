package main

import (
	"strings"
	"testing"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/config"
)

func TestLoadSettings(t *testing.T) {
	s, err := loadSettings(config.FromMap(map[string]string{
		"TARPIT_UPSTREAM_URL":    "http://api:8000",
		"TARPIT_REDIS_ADDRS":     "r1:6379,r2:6379",
		"TARPIT_TRUSTED_PROXIES": "10.0.0.0/8",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if s.upstream.Host != "api:8000" || len(s.redisAddrs) != 2 || !s.failOpen || s.listenAddr != ":8080" {
		t.Fatalf("unexpected settings %+v", s)
	}
}

func TestLoadSettingsReportsEveryProblem(t *testing.T) {
	_, err := loadSettings(config.FromMap(map[string]string{
		"TARPIT_UPSTREAM_URL":  "ftp://nope",
		"TARPIT_TLS_CERT_FILE": "cert.pem",
		"TARPIT_CONTROL_URL":   "http://control:8081",
		"TARPIT_FAIL_OPEN":     "sometimes",
	}))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"http or https", "set together", "TARPIT_CONTROL_TOKEN", "TARPIT_FAIL_OPEN"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error is missing %q:\n%v", want, err)
		}
	}
}

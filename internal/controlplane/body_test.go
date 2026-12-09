package controlplane

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("i/o timeout") }

func TestReadJSONAnswers413WhenTooLarge(t *testing.T) {
	big := `{"name":"` + strings.Repeat("a", maxBodyBytes) + `"}`
	rec := httptest.NewRecorder()
	var v struct{ Name string }
	if readJSON(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big)), &v) {
		t.Fatal("accepted an oversized body")
	}
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413", rec.Code)
	}
}

func TestReadJSONAnswers400ForBadJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	var v struct{ Name string }
	if readJSON(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":`)), &v) {
		t.Fatal("accepted broken JSON")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", rec.Code)
	}
}

func TestReadBodyTellsSizeFromReadFailures(t *testing.T) {
	rec := httptest.NewRecorder()
	big := strings.NewReader(strings.Repeat("a", maxBodyBytes+1))
	if _, ok := readBody(rec, httptest.NewRequest(http.MethodPost, "/", big)); ok || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: ok=%v code=%d", ok, rec.Code)
	}

	rec = httptest.NewRecorder()
	if _, ok := readBody(rec, httptest.NewRequest(http.MethodPost, "/", failingBody{})); ok || rec.Code != http.StatusBadRequest {
		t.Fatalf("failed read: ok=%v code=%d", ok, rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	securityHeaders(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/me", nil))
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v", rec.Header())
	}
}

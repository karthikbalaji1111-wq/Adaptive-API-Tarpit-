package telemetry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAdminHandler(t *testing.T) {
	healthy := true
	h := AdminHandler(NewRegistry(), Check{Name: "db", Fn: func(context.Context) error {
		if healthy {
			return nil
		}
		return errors.New("down")
	}})

	get := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	if rec := get("/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("healthz: %d", rec.Code)
	}
	if rec := get("/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("readyz healthy: %d", rec.Code)
	}
	healthy = false
	if rec := get("/readyz"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "db: down") {
		t.Fatalf("readyz unhealthy: %d %q", rec.Code, rec.Body.String())
	}
	if rec := get("/metrics"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "go_goroutines") {
		t.Fatalf("metrics: %d", rec.Code)
	}
}

func TestNewLogger(t *testing.T) {
	var sb strings.Builder
	log, err := NewLogger(&sb, "warn", "svc")
	if err != nil {
		t.Fatal(err)
	}
	log.Info("hidden")
	log.Warn("shown")
	if strings.Contains(sb.String(), "hidden") || !strings.Contains(sb.String(), `"service":"svc"`) {
		t.Fatalf("unexpected output %q", sb.String())
	}
	if _, err := NewLogger(&sb, "loud", "svc"); err == nil {
		t.Fatal("bad level should fail")
	}
}

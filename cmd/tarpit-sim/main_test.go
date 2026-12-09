package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHeaderFlag(t *testing.T) {
	var h headerFlag
	if err := h.Set("X-Api-Key: abc"); err != nil {
		t.Fatal(err)
	}
	if err := h.Set("Accept:application/json"); err != nil {
		t.Fatal(err)
	}
	if err := h.Set("no-colon"); err == nil {
		t.Fatal("want an error for a header without a colon")
	}
	if got := h["X-Api-Key"]; len(got) != 1 || got[0] != "abc" {
		t.Fatalf("X-Api-Key = %v", got)
	}
	if got := h["Accept"]; len(got) != 1 || got[0] != "application/json" {
		t.Fatalf("Accept = %v", got)
	}
}

func TestRunRejectsUnknownCommand(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"nope"}, &out); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("err = %v", err)
	}
	if err := run(context.Background(), []string{"help"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "tarpit-sim mix") {
		t.Fatalf("help output = %q", out.String())
	}
}

func TestLoadCommand(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("X-Api-Key") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	defer srv.Close()

	var out bytes.Buffer
	args := []string{"load", "-url", srv.URL, "-c", "2", "-duration", "200ms", "-warmup", "0s", "-H", "X-Api-Key: k", "-json"}
	if err := run(context.Background(), args, &out); err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out.String())
	}
	if hits.Load() == 0 {
		t.Fatal("no request reached the server")
	}
	if err := run(context.Background(), []string{"load", "-c", "0"}, &out); err == nil {
		t.Fatal("zero workers should be refused")
	}
}

func TestReportCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report.json")
	raw := `{"judged":true,"kinds":{"human":{"clients":2,"requests":10,"addresses":2,"flagged":0}}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(context.Background(), []string{"report", path}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "human") || !strings.Contains(out.String(), "flagged") {
		t.Fatalf("report output = %q", out.String())
	}
	if err := run(context.Background(), []string{"report"}, &out); err == nil {
		t.Fatal("report without a file should fail")
	}
	if err := run(context.Background(), []string{"report", filepath.Join(t.TempDir(), "missing.json")}, &out); err == nil {
		t.Fatal("a missing report should fail")
	}
}

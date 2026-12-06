package main

import (
	"bytes"
	"context"
	"strings"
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

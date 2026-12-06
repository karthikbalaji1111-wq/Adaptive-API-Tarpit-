package config

import (
	"strings"
	"testing"
	"time"
)

func TestEnv(t *testing.T) {
	e := FromMap(map[string]string{
		"NAME":    " tarpit ",
		"ON":      "true",
		"WAIT":    "250ms",
		"LIST":    "a, b,,c ",
		"BAD_B":   "maybe",
		"BAD_D":   "-1s",
		"BLANK":   "   ",
		"MISSING": "",
	})

	if e.String("NAME", "x") != "tarpit" || e.String("NOPE", "x") != "x" || e.String("BLANK", "d") != "d" {
		t.Fatal("String")
	}
	if !e.Bool("ON", false) || e.Bool("NOPE", false) {
		t.Fatal("Bool")
	}
	if e.Duration("WAIT", 0) != 250*time.Millisecond {
		t.Fatal("Duration")
	}
	if got := e.List("LIST"); strings.Join(got, "|") != "a|b|c" {
		t.Fatalf("List = %v", got)
	}
	if e.Err() != nil {
		t.Fatalf("unexpected error: %v", e.Err())
	}

	e.Bool("BAD_B", false)
	e.Duration("BAD_D", time.Second)
	e.Required("MISSING")
	err := e.Err()
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"BAD_B", "BAD_D", "MISSING is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q is missing %q", err, want)
		}
	}
}

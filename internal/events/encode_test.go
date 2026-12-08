package events

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClip(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"short", 10, "short"},
		{"exactly", 7, "exactly"},
		{"abcdef", 3, "abc"},
		// "é" is two bytes; cutting inside it drops the whole character.
		{"aé", 2, "a"},
		{"日本", 4, "日"},
		{"日本", 2, ""},
	}
	for _, c := range cases {
		if got := clip(c.in, c.n); got != c.want {
			t.Errorf("clip(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func TestEventCapsClientChosenFields(t *testing.T) {
	e := Event{
		Method:    strings.Repeat("M", 100),
		Path:      "/" + strings.Repeat("é", 4000),
		UserAgent: strings.Repeat("u", 10_000),
	}
	// The time is in ClickHouse's layout, so read the fields as strings.
	var back map[string]any
	if err := json.Unmarshal(e.AppendJSON(nil), &back); err != nil {
		t.Fatal(err)
	}
	method, path, ua := back["method"].(string), back["path"].(string), back["user_agent"].(string)
	if len(method) != MaxMethod || len(ua) != MaxUserAgent {
		t.Fatalf("method %d, user agent %d bytes", len(method), len(ua))
	}
	if len(path) > MaxPath || len(path) < MaxPath-1 || !utf8.ValidString(path) {
		t.Fatalf("path is %d bytes, valid %v", len(path), utf8.ValidString(path))
	}
}
